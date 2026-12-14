# Resume Summary — Podman on GNU/Hurd

Agent handoff for continuing the Hurd port. Read this first, then
`stuff/hurd_plan.md` (the detailed boot-by-boot log, boots 1–97) for
anything referenced here.

## Task

Port Podman (`~/src/podman`, module `go.podman.io/podman/v6`, branch
`hurd`) to GNU/Hurd (`GOOS=hurd GOARCH=amd64`) with gVisor `runsc`
(machtrap platform, `~/src/gvisor`) as the sole OCI runtime. Standing
instruction each boot: "Continue fixing hurd bugs/issues." Prioritize
shipping verified code fixes over documentation-only sessions. Method:
find the smallest verified bug via guest sweeps, fix at the exact gate,
verify both directions + regressions, commit (code first, docs after).

User preferences that override defaults (from `~/.config/crush/CRUSH.md`
and boot instructions): keep responses concise (<4 lines normally);
comments mandatory for new code explaining *why* (no line numbers, no
plan IDs); avoid unnecessary changes/deep nesting; tests must call
production code; triple-bound every guest probe (host `timeout` on ssh +
inner guest `timeout` + short mid-flight checks); manage host background
shells ONLY via the job tool (`job_output`/`job_kill`), never bash
`jobs`/`kill` (broken in host `gosh`; use `/bin/kill` for qemu).

## Current state (at handoff update: boot97 close)

- Podman tips: `c5100a01c6` docs boot97 ← `c5100a01c6` docs boot96 ←
  `c5100a01c6` docs boot95 ← `a48d770fef` TTY enablement ←
  `3472cce261` host-net inspect. Tree clean at handoff.
- gVisor tips: `da2223568` ctty fd fix ← `9c1b9abaa` ctty claim ←
  `11b805aa2` termios translation ← `17d41ac37` detached-exec
  exit-status. Tree clean at handoff; expect drift (below).
- Guest VM `podman-phasec` on SSH port 9090, fresh at boot90,
  ~3.6h up at boot97 handoff, healthy. Cadence: fresh-boot if
  >~6h uptime or load bogus from orphans (see recovery notes).
  Left empty: no containers/pods, alpine only.
- Installed in guest: sentry **zz22** (50618264B; boots 91+97 fixes),
  TTY shim 9992096B at `/usr/local/libexec/podman/conmon`,
  podman 69019416B at `/tmp/podman`, catatonit 2528B at both
  `/usr/libexec/podman/catatonit` and `/usr/local/libexec/podman/catatonit`.
- Host artifacts: `/tmp/stage9090zz.tgz` = zz22 (38941146B, promoted);
  `/tmp/conmon-hurd` = TTY shim 9992096B (safe to deploy);
  `/tmp/podman-local-hurd` = 69019416B. Backups:
  `/tmp/stage9090zz21-pre22.tgz`, `/tmp/conmon-hurd-clean89` (9958392B
  pre-TTY shim), `/tmp/podman-remote-linux` (boot76 remote client,
  host-only), `/tmp/quadlet-hurd`. Diag binaries also sit in /tmp —
  never deploy them (identifiable by oversize or `strings | grep -i diag`).

### Verify state after resume (do this first, every boot)

```sh
git -C ~/src/podman log --oneline -3; git -C ~/src/podman status --short   # expect clean (or known WIP)
git -C ~/src/gvisor log --oneline -5; git -C ~/src/gvisor status --short  # expect user commits/WIP; note tip
grep -rn "//go:build.*hurd" ~/src/podman/libpod ~/src/podman/pkg/specgen --include='*.go' -l | head  # Hurd-gated surface inventory
pgrep -af podman-phasec   # qemu present? verify hostfwd=tcp:127.0.0.1:9090 in cmdline
SSH="ssh -p 9090 -i $HOME/src/hurdkit/img/keys/root_p384 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o BatchMode=yes -o IdentitiesOnly=yes"
timeout 40 $SSH root@127.0.0.1 'uptime; df -h / | tail -1; timeout 15 /tmp/podman ps -a; ls -l /usr/local/bin/gvisor-bin/gvisor_sentry /usr/local/libexec/podman/conmon'
```

If SSH refused: `pgrep -af qemu-system` + tail the boot log
(`/tmp/podman-phasec-bootN.log`) before assuming guest death.
Host OOM kills qemu repeatedly (boots 81/82/87): relaunch the SAME
VM keeping the snapshot (env in same command, verify port 9090),
then stepwise-reinstall and **verify artifact sizes** — snapshot
flush silently loses post-boot writes on host kill.

Todo discipline: recreate the full completed todo list first
(`todos` tool; boot97 close = 123 completed items, see hurd_plan.md
tail for the count), then add boot98 pending items. Keep exactly
one `in_progress`.

## Boots 91–97 (most recent; earlier history in hurd_plan.md)

- **91 TTY shipped** (`a48d770fef`): `-t`/`-it`/`exec -t` work over
  runsc console sockets (BSD pty pairs, zz19). Wedge root cause:
  long-lived watcher + `runsc create` CLI inherited libpod's stderr
  capture pipe, so `cmd.Wait`'s copy goroutine never saw EOF. Fixes:
  `spawnWatcher` detaches stdio to /dev/null; terminal create AND exec
  spawn with /dev/null stdio (stderr→session watcher.log for exec);
  `--console-socket` must precede the container ID in `runsc exec`
  args; watcher/exec-child stderr dup2'd to watcher.log (dumps
  survive). Dead `serveConsoleSocket` helper removed.
- **92 TTY-depth**: attach/EOF semantics correct (python-pipe harness),
  `exec -dt`, pod/kube TTY, API `Tty:true` all pass. Two apparent 143
  kills were `timeout` SIGTERM forwarded by libpod signal proxy —
  upstream semantics, not bugs.
- **93 TTY reconstruction**: clone preserves Tty, `generate kube`
  emits `tty: true`, healthcheck on TTY ctr, interactive attach,
  `--init -t`. One transient `--init -it` launch wedge (prompt shown,
  zero stdin reads, watcher spinning, didn't reproduce in 3 retries;
  attributed to residual load — known rare attached-launch stall
  family, see hurd_plan boot69/93).
- **94 sweep33 corners**: lowercase FROM + wildcard COPY, build secret
  in RUN, manifest honesty, compose/search honest absences.
- **95 stress**: 12 concurrent containers, 3-member pod + shared
  volume, commit of `-t` container, in-use volume honesty. Two load
  artifacts (harness timeouts), resolved by retry.
- **96 restart semantics**: `on-failure:2` exact count, success
  no-restart, manual stop suppresses `always`, TTY/never-started
  restarts.
- **97 shipped two gVisor fixes (zz22)**:
  1. `11b805aa2` termios translation (`pkg/sentry/fsimpl/host/ioctl_hurd.go`):
     Hurd BSD flag/Cc layouts ≠ Linux; previous raw copy scrambled
     everything (VINTR in VSTART, ISIG clear while set, wrong
     erase/kill chars; guest `stty` garbage). Now Cc index remap
     (Hurd-only VDSUSP/VSTATUS dropped, VSWTC zeroed), per-bit flag
     translation, CBAUD↔speed mapping.
  2. `9c1b9abaa`+`da2223568` ctty claim: sentry claims console replica
     as controlling terminal at Loader.Run (`ioctl(TIOCSCTTY)` +
     `tcsetpgrp` via new `hostunix.ClaimControllingTTY`, Hurd cgo;
     Linux twin no-op) on fd `startingStdioFD` (253 — the stdioFD
     wrappers read -1 after import release). Ctrl-C now delivers:
     host LD → SIGINT to sentry fg pgrp → sighandling →
     `DeliverToForegroundProcessGroup`. Verified: trap exit 42,
     DEL-erase and ^U editing correct. A read-path VINTR-scan design
     was implemented and reverted pre-ship (host LD + claim is the
     single upstream mechanism).

## Key architecture facts (verified, hard-won)

- **Only runtime**: gVisor runsc machtrap. Stage builds: commit gVisor
  first, then `STAGE_TGZ=/tmp/stage9090zzN.tgz ~/src/gvisor/sync-go-export-hurd.sh`;
  promote to `/tmp/stage9090zz.tgz` only after guest verification.
  Test-only/shim-only gVisor commits never justify a stage.
- **Net**: net=none only (host mode = no-op sentry-private loopback;
  inspect now reports `host` faithfully since `3472cce261`, traffic
  still cannot cross). Bridge default errors honestly rc125.
- **Images**: Linux images under machtrap; bare `run <image>` needs
  `--platform linux/amd64` pull first (never rmi the only alpine tag).
  Guest `/tmp` is tmpfs (invisible to cp/commit — use `/root/` paths).
- **catatonit**: nolibc only (glibc segfaults pre-main in guest —
  Mach ports required, boot63 closed). Source+binary durable in
  `stuff/catatonit/`; stage tarball does NOT contain it — scp separately
  to BOTH libexec paths on fresh installs.
- **Shim** (`cmd/conmon-hurd/main.go`): parent/watcher/exec-child
  protocol; deferred accept (phase-2) due to Hurd forkExec deadlock
  with blocked Accept; replay buffer caps (65536 frames/1MiB, boot85);
  terminal mode = single PTY shuttle framed as stdout. **Any new
  long-lived spawn must NOT inherit libpod stdio pipes** (boot91).
- **Healthchecks**: pidfile shell loop (no systemd); Dockerfile
  HEALTHCHECK needs `build --format docker` (OCI format drops it).
- **Checkpoint/restore**: fail-fast honest errors (state dump
  unimplemented on machtrap).
- **Attach stdin floods**: 1MiB socket buffers in `openUnixSocket`
  (boot89; pflocal rejects SEQPACKET datagrams > SO_SNDBUF forever).
- **Guest procfs**: only exe/cmdline/environ/maps/stat/statm/status —
  no fd/task dirs, no wchan. `tty_nr`/`tpgid` in stat read 0 even for
  ctty-holding processes (verified boot97 native probe — don't trust
  them). Process discovery = python cmdline scan (`/tmp/scan91.py` on
  guest, rebuild via scp if guest was fresh-booted; scans for
  `conmon`/`runsc`/`podman`). Goroutine dumps need stderr→FILE
  (podman client `2>file`; shim watcher/exec-child dup2 to
  watcher.log permanently since boot91). Sentry loader warnings do
  NOT reach oci-log on this path (0B file) — write diag results to a
  guest /tmp file instead when needed.
- **Hurd Go stdlib quirks**: no `syscall.Poll`/`Syscall`/`FcntlF...`
  exports (probes use cgo/libc or raw asm); HAS `syscall.Dup2`,
  `Recvmsg`/`Sendmsg` + `ParseUnixRights`, `SysProcAttr.Setsid`,
  `Fcntl` F_GETFL/F_SETFL. `go vet` unsupported for hurd; plain
  `go build ./pkg/...` in gvisor fails on generated protos — stages
  only via the sync script. Host-built nolibc probes die rc137
  natively in guest (Hurd loader) though fine inside sentry — prefer
  guest-gcc or host-Go probes for guest-native work. Syscall ABI:
  a4=r10 (boot62 r10 bug is canonical warning).
- **TTY/ctty (boot97)**: host pty LD converts VINTR/VQUIT/VSUSP →
  signals fg pgrp; sentry claims ctty at Loader.Run so signals land
  on sentry pgrp → sighandling forwards to guest fg. Interactive
  ash also handles ^C itself (raw mode) — that's why shells seemed
  fine before the fix; fg `sleep` under `sh -c` is the discriminant.
- **Harness discipline**: foreground single-ssh-call guest scripts
  with internal timeouts (setsid+poll unreliable); sequential
  single-name stop/rm (multi-name races DB lock); capture rc without
  pipes (pipe rc lies); ALWAYS `--network none` on runs; never wrap
  attached/TTY runs in guest `timeout` expecting TERM semantics
  without remembering the signal proxy forwards it (looks like a
  container kill — it's correct); quote guest `$x` carefully.
- **pflocal load**: accumulates over hours; audit orphaned
  conmon/runsc trees (cmdline scan) before trusting load numbers.
  Wedge cleanup: exact-pid `kill -9` tree → `rm -f` → verify empty.

## Build/test incantations

```sh
# Hurd cross-build (per shell)
export GOROOT=$HOME/src/golang-hurd/go PATH=$GOROOT/bin:$PATH
export GOOS=hurd GOARCH=amd64 CC=$HOME/opt/x86_64-gnu/bin/x86_64-gnu-gcc
export CGO_ENABLED=1 CGO_LDFLAGS="-static" GOTOOLCHAIN=local GOCACHE=/tmp/gocache88
go build -C ~/src/podman -tags "exclude_graphdriver_btrfs exclude_graphdriver_overlay containers_image_openpgp" -o /tmp/podman-local-hurd ./cmd/podman
go build -C ~/src/podman -o /tmp/conmon-hurd ./cmd/conmon-hurd
# gVisor: COMMIT FIRST, then:
STAGE_TGZ=/tmp/stage9090zzN.tgz ~/src/gvisor/sync-go-export-hurd.sh
grep -n <symbol> /tmp/gvisor-go-export/<file>   # verify exported
cp /tmp/stage9090zzN.tgz /tmp/stage9090zz.tgz    # promote AFTER guest verify
# VM (fresh): env MUST be in same command; verify hostfwd=9090 in cmdline:
# cd ~/src/hurdkit && NAME=podman-phasec SSH_PORT=9090 RAM_MB=4096 MODE=virtio nohup bash scripts/hurd_vm.sh virtio > /tmp/podman-phasec-bootN.log 2>&1 &
SSH="ssh -p 9090 -i $HOME/src/hurdkit/img/keys/root_p384 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o BatchMode=yes -o IdentitiesOnly=yes"
SCP="scp -O -P 9090 -i $HOME/src/hurdkit/img/keys/root_p384 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=15"
# ALWAYS: timeout NNN $SSH ... 'bash /tmp/script.sh'  (guest scripts via scp; verify bytes with head -3)
```

Fresh guest install (stepwise, mkdir first): scp stage+shim+podman+
`stuff/catatonit/catatonit` → untar stage to `/usr/local/bin/` →
`mkdir -p /usr/local/libexec/podman /usr/libexec/podman` → shim →
catatonit to BOTH paths → podman to `/tmp/podman` → `storage.conf`
(vfs, graphroot `/run/podman-storage`, runroot `/run/podman-runroot`) →
`policy.json` `{"default":[{"type":"insecureAcceptAnything"}]}` → verify
each artifact by size → background pull
`timeout 600 /tmp/podman pull --platform linux/amd64 docker.io/library/alpine:latest`,
check pull.out tail.

Core regressions (all should pass; guest scripts in /tmp may need
re-scp after fresh boot: `accept91.sh`, `sweep36.sh`, plus probes
`ctrlc97d.py`, `edit97.py`): echo, attached read
(`got:hello-line len=10`), `--read-only` inner EROFS rc1, `--init`
exit 7, stdin flood 4000 md5 exact, clone round-trip, healthcheck
healthy, pod lifecycle, `-t`/`-it`/`exec -t` (rc0; `-it sh` exit 7
by rc), checkpoint rc125 fast, bridge rc125 honest, Ctrl-C via
attach pipe → trap exit 42, DEL/^U editing in `-t sh`, guest
`stty -a` sane (intr=^C, min=1 time=0).

Gotchas that cost hours (don't repeat):

- `podman create` (not started) has NO config.json in userdata —
  copy specs from a RUNNING container for manual runsc probes.
- Manual `runsc create --console-socket` needs the listener up
  BEFORE create dials, and the podman rootfs alive (deleted on rm).
- `timeout` wrapping `podman attach`/attached runs forwards TERM
  into the container via signal proxy (looks like a mystery kill).
- Killing only the sentry can leave a spinning watcher behind;
  re-scan cmdlines after the first kill.
- `stty` in-guest reads guest stdin: with `-t` but no `-i`, stdin
  probes mislead; the earlier "Not a tty" + garbage readings came
  from that combination, not the PTY itself.
- Diag builds must be committed before stage builds (export
  reconciles from HEAD) and reverted + strings-checked after.
  Pattern used boot97: diag commit → build → probe → reset soft →
  fix commit → rebuild clean stage.

## Remaining known limitations (by design, don't "fix")

- Host networking impossible (sentry-private loopback only).
- Checkpoint/restore unreachable (fail-fast both directions).
- glibc guest binaries impossible (nolibc/raw-syscall only).
- `podman top`, pause, quadlet *management* (needs systemd D-Bus),
  `system migrate` edge cases: honest stubs/absences.
- Rare attached-launch stall flake (boot69 family; never reproduced
  on demand — if seen, capture bundle watcher.log while hung).
- Pre-boot71 containers can't clone; pre-boot90 host containers
  inspect NetworkMode as "none" (recreate them).

## Suggested next steps

1. Verify state per the checklist above (tips vs `c5100a01c6`/
   `da2223568`, WIP intact?, guest uptime/load/sizes; fresh-boot
   if >6h or qemu dead).
2. zz23 only if new sentry/runsc-path gVisor commits landed beyond
   `da2223568` (check `git log` + symbol-grep the export tree;
   shim-only/test-only don't count). If the user has WIP in flight,
   check again later in the boot — commits land mid-session often.
3. New sweep surfaces: terminal resize (`stty size` after
   `podman exec --resize` / API hijack resize), `-t` with
   `--log-driver passthrough-tty` honesty (passthrough attach is
   rejected upstream for attach; verify run behavior), kube
   `stdin: true` + tty combos, build RUN tty expectations (buildah
   has no tty — expect honest behavior), `podman exec -it` with
   detach-keys sequence, API `POST /containers/{id}/attach` with
   Tty streams, ^Z/^\\ delivery (same LD path as ^C), winsize
   propagation (TIOCSWINSZ → guest SIGWINCH; `stty size` round-trip).
4. Watch items: `stty intr ^C isig` reported "cannot perform all
   requested operations" once on zz20 (partial-apply quirk —
   recheck on zz22; likely a speed/flag the Hurd pty rejects);
   load spikes → cmdline scan for orphans before blaming new code.
5. Checkpoint: append boot entry to `stuff/hurd_plan.md`
   (`git add -f`), commit docs separately from code. Never
   `go mod vendor` without restoring vendor Hurd files
   (`git checkout hurd -- vendor/`). Keep greps narrowly scoped.
   Commits must be signed (`git commit -s`, DCO) with NO agent
   attribution trailers (per AGENTS.md LLM policy).

## How to choose the next task (decision procedure)

Every surface from sweeps 11–36 has been probed at least once and
passes or fails honestly. Remaining work, in priority order:

1. **New gVisor commits**: if the user's tip advanced with
   sentry/runsc-path changes, build the next zz stage, install,
   run acceptance. Bisect any regression to the exact commit.
2. **Recurrence hunt**: if load spikes, wedges, or flakes recur,
   capture evidence while hung (watcher.log, goroutine dumps to
   files, cmdline scans) before cleaning up. The attached-launch
   stall flake (boot69 family) is the top open unknown.
3. **Depth probes on half-verified surfaces**: winsize/resize,
   ^Z/^\\, passthrough-tty, API attach with Tty, kube stdin+tty,
   detach-keys on exec — each is a small triple-bounded guest
   script; expect honest-upstream or pass, fix only verified bugs.
4. **Regression re-verification after any change**: accept91 +
   sweep36 + the specific boot that shipped the touched area.
5. **Docs-only boot** (last resort, user challenged this once):
   acceptable only after 1–4 are exhausted; still append to
   hurd_plan.md and commit.

Classify every anomaly before fixing: Hurd bug (fix), upstream
semantics (document in hurd_plan.md, e.g. timeout-TERM forwarding,
`generate spec` no CLI consumer, HEALTHCHECK docker-format rule),
or harness artifact (fix the probe, note it). Never "fix" upstream
behavior locally.

## Boots 1–90 (condensed — full log in hurd_plan.md)

- 1–53: remote client, quadlet, libpod ABI path, pull/import/create,
  volumes, detached/attached lifecycle, exec, cp, commit, build,
  guest-write persistence, poll/watcher hardening series, stats via
  `runsc events -stats`, signal-number translation (SIGUSR1=30 etc.),
  attached stdin EOF, FIFO blocking, sequential-IO offset.
- 54–57: pollEOF/socketpair discrimination; monitorGofer killed
  healthy sandboxes (POLLOUT-presence watch shipped zz9); glibc
  guest tools proven impossible (Mach ports), nolibc-only rule.
- 58–60: fresh-boot recipe; `--read-only` EROFS synthetic-dentry
  fix; detached-exec self-dial fix; `-t` fast-reject (boot91 superseded).
- 61–63: pods work (overlay bind-return `overlay_hurd.go`, catatonit
  nolibc durable in `stuff/catatonit/`, ConfigureMMap private
  page-cache fallback); `--init` r10 syscall-ABI bug in catatonit.
- 64–67: healthcheck pidfile loop (boot65), `update` cgroup skip,
  commit pause-skip; zz13 host TTY ioctls for passed PTYs.
- 68–72: quadlet generator cross-built; clone NetMode recording fix
  (`WithNetMode`, boot71); zz15/zz16 hostunix waves.
- 73: kube-play default net=none; `system service` API enabled on
  Hurd (30 server files retagged + `service_hurd.go`, stdlib
  `syscall.Dup2` for stdin — x/sys shim lacks it).
- 74: compat stats "hang" = streaming-by-default (harness artifact);
  orphaned boot69 watcher lesson (audit cmdlines for load).
- 75: `exec -t` fast-reject (boot91 superseded).
- 76: fresh boot + remote client verified (Linux remote binary via
  ssh tunnel + named connection).
- 77: checkpoint fail-fast guard (hangs/wedges sandbox on machtrap).
- 78–80: restore honesty, commit --squash, HEALTHCHECK needs
  `--format docker` (buildah OCI drops it — upstream, all platforms).
- 81: infra rootfs run-dir seeding (`createInitRootfs` Hurd-only);
  kube `--wait` service-ctr chain verified; host OOM guest rollback
  lesson (check qemu + boot log on SSH refusal, verify sizes).
- 82–84: zz17; host-network semantics settled (no-op loopback);
  wait-condition upstream semantics (`libpod/container_api.go`
  pollStates return immediately); `generate spec` no CLI consumer.
- 85: attached-output head loss fixed (replay frame cap 256→65536,
  `534866607d`); byte cap binds only for huge lines.
- 86: 20000-line attached/exec floods md5-exact; API versioned paths
  (`/v1.0.0/...` 200, unversioned 404 upstream shape).
- 87: zz18 (O_PATH routing); stdin flood wedge found OPEN.
- 88: zz19 (55 commits: hostunix wave, console BSD PTYs, hostnet
  enablement); wedge localized client-side pre-first-Write.
- 89: wedge ROOT-CAUSED: detach.Copy 32KiB datagrams > pflocal
  SO_SNDBUF (16384) → EAGAIN forever; fix 1MiB buffers in
  `openUnixSocket` (`534866607d`).
- 90: fresh boot; host-network inspect bug fixed (`3472cce261`,
  `namespaces_hurd.go` Net switch + `WithNetMode` surfacing);
  manual runsc console-socket proof; shim TTY WIP wedged → parked
  (shipped boot91).

## Host-side checks (fast, no guest)

Upstream validation targets exist but assume a Linux host toolchain:

```sh
make -C ~/src/podman validatepr    # format+lint+checks (needs Linux host deps; btrfs headers may fail — not a code error)
make -C ~/src/podman lint          # golangci-lint only
make -C ~/src/podman localunit     # unit tests (ginkgo) — Linux-oriented
GOOS=linux go vet ./pkg/domain/infra/abi/  # fails on host btrfs version.h — ignore, use gofmt + hurd build as the gate
export GOROOT=$HOME/src/golang-hurd/go PATH=$GOROOT/bin:$PATH GOTOOLCHAIN=local
gofmt -l <changed .go files>       # must be clean before every commit
```

The reliable gates in this environment are: `gofmt -l` clean,
Hurd cross-build succeeds, guest acceptance passes. `go vet` is
unsupported for hurd.

## Environment & working conventions

- Host shell is `gosh`: host `kill` builtin broken (use `/bin/kill`
  for qemu; in-guest bash builtin kill works, incl. `-QUIT` dumps).
  50 background-job cap — manage via job tool only.
- Cross gcc needs full path: `~/opt/x86_64-gnu/bin/x86_64-gnu-gcc`
  (bare name not in PATH on host). Hurd headers:
  `~/opt/x86_64-gnu-hk2/include/` (bits/termios.h is authoritative
  for termios layouts).
- Podman `.cache` corruption happened boot88 (`could not import
  fmt`) — keep `GOCACHE=/tmp/gocache88`.
- Linker warnings (getgrnam/dlopen/madvise/execstack getpwuid) are
  normal noise; filter with
  `grep -iv "warning:\\|getgr\\|getpwnam\\|madvise\\|dlopen\\|init-first"`.
- Guest root fs 3.0G: prune containers/images and guest /tmp/*.tgz
  before long loops; ENOSPC rc125 mimics stalls.
- `stuff/` is globally gitignored — `git add -f` for hurd_plan.md
  and this file. Never `go mod vendor` without restoring vendor
  Hurd files (`git checkout hurd -- vendor/`).
- Commits: signed (`git commit -s`), DCO, NO agent trailers
  (AGENTS.md LLM policy). Code commits before docs commits.
  gVisor fixes: commit in gVisor repo first (sync reconciles from
  HEAD), message explains user-facing impact, not file lists.
- File map for Hurd-specific code: `libpod/*_hurd.go`,
  `pkg/specgen/generate/namespaces_hurd.go`,
  `cmd/conmon-hurd/main.go` (the shim, ~2700 lines),
  `cmd/podman/system/service_hurd.go`,
  `pkg/api/handlers/compat/containers_stats_hurd.go`,
  vendor `overlay_hurd.go`; gVisor: `pkg/sentry/fsimpl/host/ioctl_hurd.go`
  (termios), `runsc/console/console_hurd.go` (BSD pty pairs),
  `runsc/sandbox/network_hurd.go`, `pkg/sighandling/sighandling_signal_hurd.go`.
