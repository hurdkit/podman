/* catatonit for Hurd guest PID1, nolibc edition.
 * Why nolibc: glibc static Hurd binaries segfault in the gVisor sentry
 * during early __libc_start_main Mach-port initialization (verified
 * boot61: any glibc static binary crashes before main, raw-syscall
 * nostdlib binaries run fine). Pod infra only needs "catatonit -P"
 * pause semantics: reap children, exit on SIGTERM/SIGINT. This uses
 * raw Linux syscalls (rt_sigaction, rt_sigprocmask, wait4) directly,
 * which the sentry implements for guest processes. No libc, no TLS,
 * no Mach ports. Non-pause mode forks+execs the payload and forwards
 * signals, mirroring upstream catatonit subset podman --init needs.
 */
/* Syscall ABI: 4th arg goes in r10, 5th in r8, 6th in r9. Passing the
 * 4th arg in rdx (C calling convention) breaks 4+-arg syscalls: wait4
 * then gets rusage=options-value -> EFAULT after reaping, and
 * rt_sigaction gets a garbage sigsetsize. sys3 is only correct for
 * 3-arg syscalls (a3 in rdx); use sys4/sys6 wherever a 4th+ arg exists. */
static long sys3(long n, long a1, long a2, long a3)
{
	long r;
	__asm__ volatile("syscall" : "=a"(r)
			 : "a"(n), "D"(a1), "S"(a2), "d"(a3)
			 : "rcx", "r11", "memory");
	return r;
}

static long sys4(long n, long a1, long a2, long a3, long a4)
{
	long r;
	register long r10 __asm__("r10") = a4;
	__asm__ volatile("syscall" : "=a"(r)
			 : "a"(n), "D"(a1), "S"(a2), "d"(a3), "r"(r10)
			 : "rcx", "r11", "memory");
	return r;
}

#define SYS_write 1
#define SYS_fork 57
#define SYS_execve 59
#define SYS_exit 60
#define SYS_wait4 61
#define SYS_kill 62
#define SYS_rt_sigaction 13
#define SYS_rt_sigprocmask 14
#define SYS_rt_sigsuspend 130
#define SYS_exit_group 231

#define SIGCHLD 17
#define SIGTERM 15
#define SIGINT 2

static volatile long got_sigchld;
static volatile long got_signal;

static void on_sigchld(int sig)
{
	(void)sig;
	got_sigchld = 1;
}

static void on_signal(int sig)
{
	got_signal = sig;
}

/* struct kernel_sigaction for x86_64: handler, flags, restorer, mask[16]. */
struct k_sigaction {
	void *handler;
	unsigned long flags;
	void *restorer;
	unsigned long mask[16];
};

static void restorer(void)
{
	/* SAF_REQ against missing restorer: rt_sigreturn via syscall 15. */
	long r;
	__asm__ volatile("syscall" : "=a"(r) : "a"((long)15) : "rcx", "r11", "memory");
	__builtin_unreachable();
}

static int sigaction_raw(int sig, void *handler)
{
	struct k_sigaction sa;
	for (int i = 0; i < 16; i++)
		sa.mask[i] = 0;
	sa.handler = handler;
	sa.flags = 0x04000000UL; /* SA_RESTORER */
	sa.restorer = (void *)restorer;
	long r = sys4(SYS_rt_sigaction, sig, (long)&sa, 0, 8);
	return r < 0 && r > -4096 ? -1 : 0;
}

static int str_eq(const char *a, const char *b)
{
	int i = 0;
	while (a[i] && a[i] == b[i])
		i++;
	return a[i] == b[i];
}

static void write_str(const char *s)
{
	int n = 0;
	while (s[n])
		n++;
	sys3(SYS_write, 2, (long)s, n);
}

/* Entry stub in asm: a C _start would capture rsp only after the
 * compiler prologue (pushes/sub) has moved it, corrupting argc/argv.
 * The stub passes the initial rsp (argc, argv..., NULL, envp...) in
 * rdi to c_start. */
__asm__(
	".globl _start\n"
	"_start:\n"
	"mov %rsp, %rdi\n"
	"and $-16, %rsp\n"
	"call c_start\n"
	"mov $231, %rax\n"
	"xor %rdi, %rdi\n"
	"syscall\n");

void c_start(long *sp)
{
	long argc = sp[0];
	char **argv = (char **)(sp + 1);

	int pause_mode = 0;
	int i = 1;
	while (i < argc) {
		if (str_eq(argv[i], "--")) {
			i++;
			break;
		}
		if (str_eq(argv[i], "-P")) {
			pause_mode = 1;
			i++;
			continue;
		}
		if (str_eq(argv[i], "-V") || str_eq(argv[i], "--version")) {
			write_str("tini version 0.2.1_catatonit\n");
			sys3(SYS_exit, 0, 0, 0);
		}
		if (str_eq(argv[i], "-h")) {
			write_str("usage: catatonit [-P] [--] <prog> [args...]\n");
			sys3(SYS_exit, 0, 0, 0);
		}
		break;
	}
	if (!pause_mode && i >= argc) {
		write_str("usage: catatonit [-P] [--] <prog> [args...]\n");
		sys3(SYS_exit, 1, 0, 0);
	}

	sigaction_raw(SIGCHLD, (void *)on_sigchld);
	sigaction_raw(SIGTERM, (void *)on_signal);
	sigaction_raw(SIGINT, (void *)on_signal);
	sigaction_raw(13, (void *)on_signal); /* SIGPIPE: swallow, parent decides */
	sigaction_raw(10, (void *)on_signal); /* SIGUSR1 forward in non-pause */

	long pid1 = 0;
	if (!pause_mode) {
		long child = sys3(SYS_fork, 0, 0, 0);
		if (child < 0) {
			write_str("catatonit: fork failed\n");
			sys3(SYS_exit, 1, 0, 0);
		}
		if (child == 0) {
			/* execve does not search PATH, but OCI --init payloads are
			 * bare names (e.g. /run/podman-init -- echo ...). On ENOENT
			 * for a slash-less name, retry via /bin/sh -c with the
			 * payload rejoined (simple space join; podman --init
			 * commands with quoting should use absolute paths). */
			long envp_arg = (long)(sp + 1 + argc + 1);
			long r = sys3(SYS_execve, (long)argv[i], (long)&argv[i], envp_arg);
			if (r < 0 && r > -4096 && argv[i][0] != '/' && i < argc) {
				static char joined[2048];
				int pos = 0;
				for (int k = i; k < argc; k++) {
					if (k > i && pos < 2040)
						joined[pos++] = ' ';
					for (int j = 0; argv[k][j] && pos < 2047; j++)
						joined[pos++] = argv[k][j];
				}
				joined[pos] = 0;
				char *sh_argv[4];
				sh_argv[0] = "/bin/sh";
				sh_argv[1] = "-c";
				sh_argv[2] = joined;
				sh_argv[3] = 0;
				r = sys3(SYS_execve, (long)"/bin/sh", (long)sh_argv, envp_arg);
			}
			write_str("catatonit: exec failed\n");
			sys3(SYS_exit, 127, 0, 0);
		}
		pid1 = child;
	}

	/* Poll wait4 directly instead of sigsuspend: in the sentry, a
	 * blocked SIGCHLD handler flag + rt_sigsuspend never woke the init
	 * when its child exited (verified boot62: payload printed, parent
	 * hung forever while wait4 polling reaps fine). sched_yield (24)
	 * between polls keeps the single-CPU guest responsive; pause mode
	 * still exits promptly on SIGTERM/SIGINT via their handlers
	 * (unblocked, flags checked each iteration). */
	for (;;) {
		for (;;) {
			int status = 0;
			long c = sys4(SYS_wait4, -1, (long)&status, 1 /* WNOHANG */, 0);
			if (c <= 0)
				break;
			if (!pause_mode && c == pid1) {
				int code;
				if ((status & 0x7f) == 0)
					code = (status >> 8) & 0xff;
				else
					code = 128 + (status & 0x7f);
				sys3(SYS_exit, code, 0, 0);
			}
		}
		if (got_signal) {
			long s = got_signal;
			got_signal = 0;
			if (pause_mode) {
				if (s == SIGTERM || s == SIGINT)
					sys3(SYS_exit, 0, 0, 0);
			} else if (pid1 > 0) {
				sys3(SYS_kill, pid1, s, 0);
			}
		}
		sys3(24 /* sched_yield */, 0, 0, 0);
	}
}
