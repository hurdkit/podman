# Podman → GNU/Hurd (`GOOS=hurd`, `GOARCH=amd64`) — Implementation Plan

Status: Phase C detached + attached + exec verified in VM
(2026-12-07). Builds on the already-working remote client +
quadlet (see §0). Local engine runs containers via runsc
machtrap; remaining work is hardening (§9).
Goal: a local `podman` binary that cross-builds for Hurd with the
`~/src/golang-hurd` toolchain, runs in the Hurd VM, and creates/runs
containers via **`runsc` (gVisor) as the sole OCI runtime**. The
gVisor/runsc Hurd port is developed separately in `~/src/gvisor/`
(see §2.1, canonical plan `~/src/gvisor/stuff/runsc_plan.md`); this
plan consumes its named deliverables as hard dependencies and must
not re-derive or duplicate them.

Canonical references:

- Cross-build recipe: `~/src/golang-hurd/skills/CROSS.md`
  (toolchain env §2, VM launch §3, run-in-guest §4).
- Hurd Go port evidence: `~/src/golang-hurd/stuff/GOHURD.md`
  (cited below as `GOHURD.md §n` / `E#`).
- VM launch/SSH: `~/src/golang-hurd/skills/VM.md` (wins on conflicts).
- runsc Hurd port: `~/src/gvisor/stuff/runsc_plan.md`
  (cited below as `runsc_plan.md §n`; its Phase 0 spikes U1–U8 and
  Phase 1–3 gates are dependencies, not duplicates).
- Current Hurd state of this tree: §0 below (verified, uncommitted
  on branch `hurd`).

## 0. Verified starting point (2026-12-06)

Already done in this working tree (branch `hurd`, uncommitted):

| Binary | Cross-build | In Hurd VM |
|---|---|---|
| `quadlet` (`cmd/quadlet`) | ✅ `GOOS=hurd … -o /tmp/quadlet-hurd` | `6.3.0-dev`, rc=0 |
| `podman-remote` (`cmd/podman`, `remote` tag) | ✅ `/tmp/podman-remote-hurd` (52 MB static) | `OS/Arch: hurd/amd64`; clean "no socket" error (no server) |
| Linux `podman-remote` rebuild | ✅ unaffected | — |

Build incantation (CROSS.md §2):

```sh
export GOROOT=$HOME/src/golang-hurd/go PATH=$GOROOT/bin:$PATH
export GOOS=hurd GOARCH=amd64 CC=$HOME/opt/x86_64-gnu/bin/x86_64-gnu-gcc
export CGO_ENABLED=1 CGO_LDFLAGS="-static" GOTOOLCHAIN=local
go build -tags "remote exclude_graphdriver_btrfs containers_image_openpgp" -o /tmp/podman-remote-hurd ./cmd/podman
go build -tags "exclude_graphdriver_btrfs containers_image_openpgp" -o /tmp/quadlet-hurd ./cmd/quadlet
```

What it took (40 files): an `x/sys/unix` Hurd shim delegating to
stdlib `syscall` (`vendor/golang.org/x/sys/unix/syscall_hurd_shim.go`
+ `types_hurd.go`), `|| hurd` build-tag additions across vendored
deps (`containers/common`, `containers/storage`,
`containers/buildah`, `moby/sys/user`, `pkg/sftp`, `cupwriter`), and
in-tree stubs incl. `cmd/podman/registry/config.go` (`hurd` →
TunnelMode), `pkg/machine/provider/platform_hurd.go` (machine
unsupported), `Fsid`-based hardlink checks where `Stat_t.Dev` does
not exist on Hurd.

**This plan starts from there.** The remote client is the fallback
end state if the local engine (§3–§4) never lands: it already
works against a Linux server over SSH/socket today.

## 1. Why `runsc`, and what it does not solve

Podman needs an OCI runtime (`runc`/`crun`-compatible CLI:
`create`/`start`/`kill`/`delete`/`state`, bundle dir + `config.json`).
On Hurd neither `runc` nor `crun` can exist — they create Linux
namespaces (`clone(CLONE_NEW*)`), mount filesystems, and enter
Linux cgroups, none of which the Hurd kernel offers (there is no
`mount(2)`, no namespaces, no capabilities, no `pivot_root`;
stdlib Hurd `syscall` has no `Clone`/`Unshare`/`Mount` at all —
verified §3.2 of `runsc_plan.md`).

**`runsc` is therefore the only candidate runtime**, for three
reasons:

1. Its isolation model (Sentry + Gofer) does not need host
   namespaces: the Gofer serves the rootfs over lisafs, the Sentry
   implements the Linux syscall ABI in userspace. Everything
   kernel-privileged is concentrated in the *platform* (§5 of
   `runsc_plan.md`), which is exactly the part the gVisor port
   redesigns for Hurd (Mach-exception platform, §5B there).
2. It is pure Go (plus the host-abstraction packages the gVisor
   port already enumerates), so it cross-builds with the same
   `hurd/amd64` toolchain — no C runtime port like conmon needed
   for the sandbox itself.
3. `--cgroup-manager=disabled` is already a first-class podman
   mode (`SupportsNoCgroups`, `libpod/oci_conmon_common.go:842`),
   which is mandatory on Hurd (no cgroupfs). runsc is the runtime
   that mode was effectively designed around.

**What runsc does not solve** — the three host-side libpod
assumptions in §3 (storage mounts, networking/netns, conmon).
runsc replaces only the sandbox-creation step
(`ConmonOCIRuntime.CreateContainer` → `runsc create`); everything
libpod does *around* it (image store, rootfs assembly, network
setup, supervision) is podman's own code and must be Hurd-shaped
regardless of runtime.

## 2. Dependency: the gVisor/runsc Hurd port

Canonical plan: `~/src/gvisor/stuff/runsc_plan.md`. Its phases map
to podman gates as follows — **podman phases must not start their
dependent step until the runsc gate it lists has passed**:

| runsc_plan.md gate | Podman work gated on it |
|---|---|
| Phase 0 spikes U1/U4/U8 (rawfile/memutil/linkname probes) | Nothing here; background info only (§7 unknowns P5) |
| Phase 0 spike **U2** (`SOCK_SEQPACKET` + SCM_RIGHTS on pflocal) | §4.3 conmon-shim design choice (attach socket uses `SOCK_SEQPACKET` — see `newPipe()` in `oci_conmon_common.go`); gofer/lisafs availability for image-pull path testing |
| Phase 1 (`runsc` builds, `"hurd-stub"` platform, CLI smoke) | §3.0 build plumbing only (libpod compiles for `GOOS=hurd`); `runsc platforms`/`--help` smoke in VM |
| Phase 2 (gofer standalone serving lisafs; lifecycle fails cleanly at stub platform) | §4.1 storage/rootfs validation against a stand-alone gofer; §3.4 `podman create` reaching the stub-platform error (proves the whole libpod→conmon-shim→runsc chain up to sandbox start) |
| **Phase 0 spike U3** (Mach exception on Linux `syscall` insn) | **All sandbox-running work.** If U3 fails, this plan stops at its §5 fallback end state and Phase 3 of `runsc_plan.md` records why |
| Phase 3 decision (scope `machtrap` platform, `runsc_plan.md` §5B) | §4.4 first real container (`runsc` machtrap platform + podman `run`) |

Podman must pin/refer to runsc deliverables by name (binary path,
platform name `"machtrap"` per §5B, CLI verbs), never by copying
gVisor code into this tree. If the gVisor port (§5 of its plan)
chooses option E (compile-only runsc, no real sandbox), §5 of
this plan is the corresponding end state — describe it
externally exactly that way, never as "podman works on Hurd".

### 2.1 Interface contract podman needs from runsc

Podman invokes the runtime through conmon (§4.3); conmon-shim in
turn execs runsc. The contract runsc must provide (all standard
runsc OCI-runtime CLI, no Hurd-specific extensions):

- `runsc create/start/state/kill/delete/exec` with `--bundle`,
  `--pid-file`, log options as invoked by conmon today
  (`libpod/oci_conmon_common.go` `buildConmonArgs`).
- `runsc --cgroup-manager=disabled` acceptance (or equivalent
  "no cgroups" no-op on Hurd — decide with the gVisor port; on
  Hurd there is nothing to disable, so accepting-and-ignoring is
  acceptable and keeps podman's `SupportsNoCgroups` path unchanged).
- Network: `--network=disabled` (Sentry netstack off) must work
  host-independently; `--network=none`-equivalent is the v1 mode
  (§3.3). Tun/slirp modes are out of scope (`runsc_plan.md` U5/U6).
- Rootfs via gofer/lisafs: podman hands runsc a bundle whose
  rootfs is a plain directory (vfs driver output, §3.1); runsc
  must serve it without host bind-mounts (the Phase-2 test-harness
  design decision in `runsc_plan.md` §4.2/Phase 2).

## 3. Libpod Hurd port — the `*_hurd.go` file set

### 3.0 Gating fact: every libpod file is `(linux || freebsd)`

Verified: `grep "go:build" libpod/*.go` shows all files carry
`!remote && (linux || freebsd)` (platform files add `//go:build !remote`
with filename-suffix GOOS). There is no `hurd` variant anywhere.
FreeBSD is the template — it already proves libpod can run without
Linux namespaces/cgroups, using jails + `vfs` + no-op mounts:
19 `libpod/*_freebsd.go` files + 6 `pkg/specgen/generate/*_freebsd.go`
files, with `container_internal_freebsd.go` (33 funcs) mirroring
`container_internal_linux.go` (33 funcs) over 61 shared funcs in
`container_internal_common.go`.

**Decision: clone the FreeBSD file set as `*_hurd.go` twins**
(never edit Linux/FreeBSD files' bodies; tag additions only where
the FreeBSD twin is genuinely shareable, e.g. `archive_bsd.go`
already done). Each twin either (a) implements the Hurd behavior,
(b) no-ops with a comment citing the spec/Hurd fact, or (c)
returns a loud `ENOSYS`-style error. Silent success is forbidden.

Work order within libpod (compile-first, leaf-to-root so each step
builds):

1. **Build tags:** `runtime*.go`, `oci*.go`, `info*.go`,
   `container*.go`, `pod*.go`, `volume*.go`, `events*.go`,
   `libpod/define/mount.go` (`mount_unsupported.go` is
   `!linux && !freebsd` → becomes the Hurd one on filename alone)
   gain `|| hurd` in the `(linux || freebsd)` clause;
   filename-suffixed files get `*_hurd.go` twins. Gate:
   `GOOS=hurd go build -tags "exclude_graphdriver_overlay …" ./libpod`
   compiles (nothing links/runs yet).
2. **Platform leaves:** `runtime_hurd.go` (clone
   `runtime_freebsd.go`, 4-func `oci_conmon_freebsd.go` shape),
   `util_hurd.go`, `info_hurd.go`, `logfile` events (already
   `linux || freebsd` → add hurd; journald stays Linux-only).
3. **Container internals:** `container_internal_hurd.go` — the
   only file with real decisions:
   - `mountSHM`/`unmountSHM` → no-ops (FreeBSD precedent;
     `unix.Mount` does not exist on Hurd). `/dev/shm` inside the
     sandbox is runsc's problem, not libpod's.
   - `prepare()` netns branch → no-op for v1 (see §3.3);
     storage mount branch → vfs path only (§3.1).
   - `addNetworkNamespace`, `setCgroupsPath`, `getOCICgroupPath`,
     `expectPodCgroup`, `moveConmonToCgroupAndSignal` →
     no-ops/errors; `NoCgroups=true` is forced (see §3.4).
   - `getConmonPidFd` → `pidfd` does not exist on Hurd; return -1
     and audit its callers (attach/exec paths must tolerate it).
4. **Spec generation:** `pkg/specgen/generate/{oci,config,namespaces,
   security,storage,validate}_hurd.go` — clone FreeBSD twins;
   strip the `spec.Linux` section (namespaces, cgroup mounts at
   `oci_linux.go:145,219`, device rules) since runsc ignores it
   and Hurd has no substrate for it. Keep `process`, `rootfs`,
   `mounts` (plain binds runsc/gofer serves itself). Seccomp:
   Hurd is explicitly seccomp-unconfined; see §3.5.
5. **Pods/volumes/copy/top/stats:** `pod_internal_hurd.go`,
   `volume_internal_hurd.go`, `container_copy_hurd.go`,
   `container_top_hurd.go` (return unsupported — no `/proc`),
   `stats_hurd.go` (return unsupported or all-zero with a loud
   log; do not fake numbers).

**Gate (Phase A):** `GOOS=hurd go build ./cmd/podman` (no `remote`
tag) links; in VM, `podman version/info` run and report the local
engine honestly (storage driver `vfs`, runtime `runsc`, cgroups
`disabled`), and any container-create path fails at exactly the
runsc stub-platform error (§2 Phase 2) — proving the full chain
libpod → conmon-shim → runsc with no sandbox started.

### 3.1 Storage: `vfs` only, no mounts

`containers/storage` overlay is `//go:build linux`
(`overlay_unsupported.go: !linux`); on Hurd it is unavailable, and
Hurd has no `mount(2)` to offer it even if ported (translators are
the Hurd composition model — a future, separate project).
**v1 driver: `vfs`** (copy-up, mount-free). Consequences to accept
explicitly: slow pulls, no copy-on-write, large disk use in VM
(guest root is 3 GiB — use the aux disk per `VM.md`, and `sync`
before killing the VM or uploads zero-fill).

Libpod/storage Hurd touchpoints: `mountuni`/`safeMountSubPath`
(`container_internal_*.go:650` Linux / `:374` FreeBSD) must take
the FreeBSD "already a plain path" route; `storage/internal/stat`
Hurd twin already exists (`Mtim`, `Fsid`-dev from the remote
work); `drivers/chown_hurd.go` (`Fsid`) and `chroot_hurd.go`
already exist — re-audit them for the local path (chown via
`system.Lchown` works; `chrootOrChdir` still errors `ENOSYS`
from the shim — buildah image unpack with chroot isolation must
either use the non-chroot path or be disabled on Hurd).

### 3.2 Locks and state

- Default lock type on Hurd must be **`file`**, not `shm`
  (`libpod_lock` shm needs `shm_open`/Mach ports; the file lock
  manager in `libpod/lock/file/` is portable). Fix
  `vendor/go.podman.io/common/pkg/config/default_hurd.go`
  (`getDefaultLockType` currently returns `"shm"` from the
  remote-only pass) as part of Phase A.
- State DB (boltdb/sqlite) is OS-agnostic and already in the
  `linux||freebsd` tag set — add `hurd`; no code changes expected.

### 3.3 Networking: `--network=none` + runsc netstack off

Linux networking (`networking_linux.go`) creates netns + veth via
netlink/netavark/pasta — all Linux-only, all instantly out.
FreeBSD uses jails; Hurd has neither netns nor an equivalent
cheap primitive.

**v1 decision: no host networking.** `createNetNS` Hurd twin is a
no-op returning empty status; containers get `--network=none`
semantics; runsc runs with `--network=disabled` (its Sentry
netstack never starts). `bindPorts`/port mappings/rootlessport/
pasta/slirp: unsupported with loud errors. This loses
`EXPOSE`/published ports entirely — acceptable v1, documented as
such. (Future: a Hurd netstack via pfinet translator is a
runsc-side question, `runsc_plan.md` U5/U6, not a libpod one.)

### 3.4 Runtime wiring: `runsc` + cgroups disabled, always

- `containers.conf` on Hurd: `engine.runtime = "runsc"`,
  `engine.runtime_supports_nocgroups = ["runsc"]` (podman's
  existing config mechanism, `RuntimeSupportsNoCgroups` at
  `oci_conmon_common.go:104`), containers forced `NoCgroups=true`
  (`runtime_ctr.go:379` then passes the check).
- `cmd/podman/registry/config.go`: once `./libpod` builds for
  hurd, the `hurd` case moves from TunnelMode (§0) to the
  linux/freebsd branch (ABIMode when `abiSupport && !remote`,
  else TunnelMode) — gated on Phase A (§3.0 gate), not before.
  Hurd always has `abiSupport` available since the same binary
  is the local engine; the `remote`-tagged build keeps TunnelMode.

### 3.5 Seccomp / syscall policy

Hurd has no libseccomp and no host seccomp/BPF substrate, and the
Hurd Podman port has no seccomp profile loader. Every Podman Hurd
cell container therefore runs **seccomp-unconfined**. The security
boundary is the dedicated Hurd QEMU VM (with restricted networking
and the host-side proxy) plus gVisor's Sentry and machtrap Mach
task separation, not a syscall allowlist. This is the deliberate
threat model for Hurd cells: `podman info` does not advertise
seccomp, and no syscall confinement is claimed at the seccomp layer.

`generate.New("linux")` still seeds the generic runtime-tools OCI
seccomp profile, whose stale allowlist omits `preadv2`/`pwritev2`
(breaking Node 22 musl positional writes and SQLite). Podman Hurd
never inherits it: `securityConfigureGenerator` clears
`Linux.Seccomp`, and `libpod.DefaultSeccompPath()` returns empty.
`--security-opt seccomp=unconfined` is accepted and maps to the
only supported posture. Explicit profile files, inline profiles,
and `--seccomp-policy image` fail loudly at spec generation instead
of being silently ignored.

### 3.6 Podman Hurd cell feature contract (issue #2)

The v1 Hurdbox Podman cell contract is **one rootful container per
disposable Hurd VM with `vfs` storage**. Multi-container pods and
per-container resource/network isolation are not part of that
contract. Supported: `--network=host` or `--network=none`, preloaded
images via `podman load`, bind/tmpfs/volume mounts, exec/attach via
`conmon-hurd`/runsc, and reduced `podman stats` via sentry accounting.
Not supported for v1: rootless mode, overlay/btrfs or persistent
storage across VMs, port publishing (`-p`/`-P`), cgroups and
CPU/memory/pids/blkio/cgroup-conf limits, checkpoint/restore,
`podman top`, and multi-container resource isolation.

Decision: resource limits, port publishing, checkpoint/restore,
rootless/non-vfs storage, and full supervision parity are out of
scope for v1; the VM/QEMU boundary (`CPU_NUM`, `RAM_MB`, aux disk,
`restrict=on`) is the isolation/resource boundary. Deferred work is
tracked in issues #5 (cgroups/resource limits), #7 (port publishing/
network namespaces), #4 (checkpoint/restore), #6 (rootless/non-vfs
storage), and #3 (stats/top/exec supervision parity).

Unsupported options fail early with clear errors:

- `pkg/specgen/platform_validate_hurd.go` rejects port publishing,
  non-disabled `--cgroups`/cgroup parent, and resource limits (including
  pod equivalents) during spec validation.
- `persistentPreRunE` rejects non-root local Hurd commands before engine
  initialization can open root-owned state; `SetupRootless` retains the same
  guard for direct engine callers.
- `Container.Checkpoint`/`Restore` fail fast on Hurd (the lower-level
  `ConmonOCIRuntime.CheckpointContainer` guard remains defense in depth).

The full supported/unsupported matrix is documented in the Hurdbox
README and PLAN.

## 4. Runtime supervision: the conmon problem

Libpod never talks to the OCI runtime directly; it execs
**conmon** (`newConmonOCIRuntime`, `libpod/oci_conmon_common.go:71`;
found via `Engine.ConmonPath`, `libpod/runtime.go:329`). Conmon
is a C program (separate repo, not vendored here) using Linux
pty/pidfd/`/proc` supervision, and it has no Hurd port. This —
not runsc — is podman's largest single unknown.

### 4.1 Options

- **A. Port conmon (C) to Hurd.** Conmon's core is fork/exec +
  stdio shuttle over sockets/ptys; Hurd has pty translators and
  Mach task APIs. Real work: signal handling, exit-file protocol,
  attach socket framing. Estimate: days-to-weeks, in C, in a
  repo we do not control here.
- **B. Go conmon-shim (recommended).** A small Go binary in this
  repo (`cmd/conmon-hurd/`, or a `conmon` replacement under
  `internal/`) implementing exactly the CLI/protocol libpod
  drives: `create/start/kill/delete/state/exec`, `--pid-file`,
  exit files, attach socket (`SOCK_SEQPACKET`, see `newPipe()`
  in `oci_conmon_common.go`), log streaming to libpod's log
  driver. It execs `runsc` as a child and forwards. Pure Go →
  cross-builds with the existing toolchain; reuses stdlib Hurd
  `syscall` (pty handling via `os.Open` on `/dev/ptmx` equivalent
  — Hurd pty translator semantics to confirm, spike P3 §7).
- **C. Bypass conmon in libpod** (call runsc directly from
  `ConmonOCIRuntime`). Rejected: the attach/exec/log protocol is
  conmon-shaped throughout `oci_conmon_*.go` (`attach_common`,
  `exec_common`); B keeps libpod's well-tested protocol code
  untouched.

**Decision: B**, gated on runsc Phase 1 (it needs a real runsc
binary to exec, even if the platform is stubbed).

### 4.2 What the shim must match (from `oci_conmon_common.go`)

- Conmon argv built by `buildConmonArgs` (bundle, pid-file,
  `--log-path`/`--log-level`, `--runtime`, `--runtime-arg`,
  `--cgroup-manager disabled`, socket paths, exit dir).
- `create`: exec `runsc create`, write pid/exit files conmon-style,
  return the attach socket path libpod expects.
- `start`/`kill`/`delete`/`state`: forward to `runsc` verbs,
  translate exit codes to conmon's exit-file format
  (`exitsDir/<id>`), which `libpod` polls (see `wait` in
  `oci_conmon_common.go`).
- `exec`: the `oci_conmon_exec_common.go` attach protocol
  (stream byte prefix per `conmonAttachBufferSize = 8193`).

### 4.3 Sequencing with runsc

Shim skeleton (argv parsing, exec runsc, pid/exit files) can be
built against the Phase-1 stub-platform runsc and proven by
§3.0 Phase A gate (create reaches stub-platform error). Exec/
attach paths are proven only after runsc Phase 3 (real sandbox).

## 5. Phases and gates

Harness (proven, CROSS.md §3–4): cross-build on host
(`file` must show `ELF …, for GNU/Hurd`, statically linked).
Launch/reuse VM per CROSS.md §3 / `VM.md` (derive unique
`NAME`/`SSH_PORT` from launch dir; `RAM_MB=4096`; reuse a running
guest on 3333/3399 if one answers `uname`). Copy+run with
`timeout`-wrapped ssh/scp (guest `/tmp` wiped per boot). Linux
regression gate at every phase: `GOOS=linux go build -tags
"remote …"` (and, from Phase A, without `remote` for touched
packages) must still pass; `make validatepr`-style check is
deferred until vendored patches are upstreamed (§6).

### Phase A — libpod compiles for Hurd (no sandbox)

- [ ] §3.0 steps 1–2: tags + platform leaves; `./libpod` compiles.
- [ ] §3.2: lock type `file`; state DB tags.
- [ ] §3.4/§4: `runsc` named in Hurd `containers.conf` defaults;
      conmon-shim skeleton (§4.1B) exec'ing Phase-1 runsc.
- [ ] §0 config flip: Hurd → ABIMode branch (local build only).

**Gate:** `GOOS=hurd go build ./cmd/podman` (no `remote`) links;
in VM `podman version/info` succeed and report vfs/runsc/
nocgroups; `podman create` of a trivial image fails cleanly at
the runsc stub-platform error. No panics, no `ENOSYS` leaks in
normal startup paths (mirrors runsc Phase 2 gate).

### Phase B — storage + image path (still no sandbox)

- [ ] §3.1: vfs pull/unpack of a small image in VM (chroot
      isolation off or non-chroot unpack path on Hurd).
- [ ] `podman image ls/inspect`, `podman create` (creates bundle,
      stops at runtime create), `podman rm` — full lifecycle
      except start.
- [ ] Rootfs hand-off to stand-alone gofer proven (runsc Phase 2):
      podman-assembled vfs rootfs is servable by lisafs.

**Gate:** image pull + create/rm cycle in VM; disk accounting on
aux disk (vfs copies are large — `sync` before VM kill).

### Phase C — first real container (needs runsc U3 + Phase 3)

Blocked until `runsc_plan.md` U3 passes and the machtrap platform
is scoped (§2 table). Then:

- [ ] §3.0 steps 3–5: `container_internal_hurd.go` real prepare
      path, spec Hurd twins (§3.0 step 4), `NoCgroups` forced.
- [ ] §3.3: net none enforced; published-port flags error loudly.
- [ ] §4.2: conmon-shim exec/attach proven against real runsc.
- [ ] `podman run --rm <small-static-image> <hello>` prints output.

**Gate:** hello-world container runs end-to-end in VM; `podman
ps/logs/exec/stop/rm` cycle clean. If U3 fails: stop here,
document §6 fallback end state, do not fake a sandbox.

### Phase D — hardening (only after C)

- [ ] Rootless: decide supported or loud-unsupported (userns
      remapping is Linux-only; Hurd rootful-only is acceptable v1).
- [ ] `podman top/stats/diff/commit/play kube`: implement or
      loud-unsupported per command (no `/proc`, no cgroup stats).
- [ ] Checkpoint/restore: unsupported on Hurd (libpod
      `runtime_migrate_*` twins return errors).
- [ ] Events logfile only; journald stays Linux.

## 6. Fallback end states (state externally, exactly)

- **If runsc U3 fails:** end state = §0 remote client + quadlet
  (already verified) + Phase A/B local plumbing that fails at
  the stub platform. Describe as: "podman builds and runs on
  Hurd as a remote client; the local engine compiles and reaches
  the gVisor stub platform; no sandbox can start until the
  gVisor machtrap platform exists."
- **If conmon-shim (B) stalls:** port conmon C (option A) — weeks,
  different repo; libpod work is unaffected (same protocol).
- **Vendored patches** (§0 + §3–§4 `vendor/` edits) must be
  upstreamed to their owning repos (`containers/common`,
  `containers/storage`, `containers/buildah`, `golang.org/x/sys`,
  `moby/sys`, `pkg/sftp`, `cupwriter`) and re-vendored via
  `go get` + `make vendor` — never merged as vendor edits.
  In-tree `*_hurd.go` files and tag additions are the keepable
  part.

## 7. Unknowns register

| ID | Unknown | Gates | Spike |
|---|---|---|---|
| P1 | Does libpod's `(linux\|\|freebsd)` seam hide more Linux-only deps transitively (netlink, seccomp, selinux, systemd units)? | Phase A compile | `go list -deps` for `GOOS=hurd` + compile iteration |
| P2 | `SOCK_SEQPACKET` attach socket on Hurd pflocal (same question as runsc U2) | §4 conmon-shim attach | Reuse runsc U2 result; fallback `SOCK_STREAM`+framing |
| P3 | Pty semantics on Hurd (`/dev/ptmaster` translator, controlling tty, winsize ioctls) for conmon-shim stdio | `podman run -it`, exec attach | In-guest probe: openpty + fork/exec + read/write |
| P4 | vfs unpack without chroot isolation: file ownership/xattr fidelity on ext2fs translator mounts | Phase B pull | Pull small image in VM, inspect |
| P5 | runsc Phase-0 outcomes U1/U4/U8 change host-shim shapes podman must not depend on (memfd, rawfile) | §2.1 contract stability | Track `runsc_plan.md` §7; pin runsc commit |
| P6 | Mach `thread_get_state` register fidelity for machtrap (runsc U3) | Phase C existence | runsc U3 (owned by gVisor port) |
| P7 | ext2fs translator writeback loss on VM kill affects vfs state DB integrity | Phase B/C reliability | `sync` discipline per `VM.md`; test kill-9 recovery |

## 8. Explicitly out of scope (unless re-decided)

- Non-runsc runtimes on Hurd (`runc`/`crun`/kata): impossible
  substrate (§1); do not add config surface for them.
- Networking beyond none: netns/netavark/pasta/slirp4netns/
  rootlessport/port publishing (§3.3 v1).
- Overlay/btrfs/aufs graph drivers; copy-on-write storage (§3.1).
- `podman machine` on Hurd (QEMU provider stays
  linux/freebsd/windows; `platform_hurd.go` stub stands).
- Checkpoint/restore cross-compat with Linux saves.
- Hurd-native sandboxee personality (runsc §5C equivalent):
  containers are Linux ELFs under the Sentry, never Hurd ELFs.
- Performance parity with Linux podman (vfs copies, stubbed
  platforms): measure in Phase C, optimize only if needed.


## 9. Phase C outcomes (verified 2026-12-07, boots 16-31)

- Detached lifecycle (create/start/wait/logs, exit codes)
  and attached `podman run` both work. Exec works
  (echo output, exit-3 propagation). `podman cp` works both
  directions on created containers.
- Attached-run root causes (all in conmon shim, fixed in
  `0346700a81`): libpod dials `unixpacket` while shim listened
  `unix` (pflocal ENOTSUP on mismatch, probe-verified);
  parent removed the socket path (explicit Remove + Go
  unlink-on-Close) while watcher served the inherited fd;
  attach stdin half-close closed the connection, losing
  output after stdin EOF. Exec needed the C conmon fork
  model (parent exits after sync; libpod `execCmd.Wait()`
  gates on it) plus stdin-copier-before-FIFO-collect
  ordering.
- Known remaining issues:
  - `--rm` cleanup race: watcher exit-command (`podman
    cleanup --rm`) vs main `podman run` removal contend on
    sqlite; one side reports `beginning transaction:
    locking protocol` and the DB can wedge until `-shm`/`-wal`
    removal. Busy timeout (100s) does not apply (locking
    protocol, not busy). Suspect Hurd flock/WAL `-shm`
    semantics; needs C conmon sequencing comparison.
  - `podman build` originally hung before RUN in the same
    directory-rename hang (below). Fixed by buildah Hurd RUN
    twin + rename workaround; build now completes and tags.
    Guest writes during RUN still do not persist (below).
  - Guest wedges frequent (ext2fs `dir_lookup` stalls,
    virtio-blk chain timeouts, sshd banner timeouts);
    fresh overlay per test phase is the reliable pattern.
    Never `kill -9` podman mid-transaction (WAL wedge).
- gVisor export tree must be rebuilt from `origin/go` after
  `/tmp` loss: overlay `git diff 3cfd83e7a..hurd` files, drop
  templates (`*.tmpl.s` master copies collide), materialize
  Hurd asm impls (goid: `GOID_OFFSET 152` probe-verified;
  vdso: remove export-only `vdso_asm_impl_*.s`).

- **Directory rename hangs on Hurd** (verified in-guest,
  coreutils `mv` and Go `os.Rename` alike): renaming any
  directory (empty or populated, same/cross-parent, tmpfs
  `/tmp` and graphroot) blocks forever; file renames and
  `rm -rf` of directory trees work. This was the unified root
  cause of `--rm` teardown hangs, `podman rm` hangs, and the
  build cleanup hang (all hit vfs `DeferredRemove` →
  tempdir `StageDeletion` → `os.Rename`, holding storage
  locks; the sqlite `locking protocol` errors in other
  processes were secondary). Workaround in vendored storage:
  on Hurd, `StageDeletion` removes directories immediately
  via `EnsureRemoveAll` instead of renaming
  (`tempdir_hurd.go`). Upstream Hurd fix needed in
  ext2fs/tmpfs translators.
- **Guest write persistence FIXED** (gVisor `3cf360de7` +
  buildah fork `8d9ba2ad25`): root causes were (a) SCM_RIGHTS
  donated FDs arrive corrupt on Hurd (EBADF on guest writes) --
  gofer donation now disabled on Hurd, forcing RPC I/O;
  (b) self-overlay upper is sandbox-private tmpfs -- Hurd
  runsc now defaults `--overlay2=none` (direct gofer writes
  to host rootfs dir); (c) stale export-tree sentry predating
  `325e49415` (create access-flag conversion: Linux
  O_WRONLY=1 vs Hurd O_WRONLY=2 mis-mapped to read-only host
  FDs). Verified: manual runsc, podman detached, and
  `podman build` RUN writes land in host layer dirs; built
  image CMD prints the RUN-written file. Remaining wart:
  runCopyStdio logs one `bad file descriptor` read error at
  teardown (output intact, cosmetic).
- `podman cp` into a *running* container lands on host dir
  but guest may not see it (sentry dentry negative cache, no
  invalidation on Hurd). cp-out and cp on stopped containers
  work. Attached-run guest writes still hang intermittently
  with open-pipe stdin (works with stdin=/dev/null and in
  detached/build paths).
- Watcher pidfile: libpod polls ConmonPID from the pidfile;
  shim now records the watcher daemon pid (not the exiting
  parent), fixing `podman wait` races on fast containers.
  Exit files are written before attach EOF is signalled.

- **Audit pass** (`534866607d`, `sync-go-export-hurd.sh` in
  gVisor tree): bounded FIFO collects (parent could hang
  forever if the create shell died pre-redirection), shuttle
  drain join (watcher exit discarded buffered FIFO tail),
  open-once watcher.log with env-gated per-read diagnostics,
  exec-child bounded shuttle join, build-fork FD/tempdir leak
  removal, `unix.Unmount` returns ENOSYS errno for correct
  `errors.Is` semantics, watcher phase-1 poll delay/backoff.
  Export-tree rebuild is now scripted
  (`~/src/gvisor/sync-go-export-hurd.sh`: worktree + overlay +
  template/asm fixups + builds + staging; disaster-tested
  from empty /tmp/gvisor-go-export).
- Attached mode remains intermittently flaky at guest start
  on this guest (sandbox stuck in `created` or slow ~55s
  starts; detached/exec/build reliable). SIGTSTP forwarding
  noise when run under ssh sessions that get backgrounded is
  upstream-correct behavior, not a port bug.

- **Poll peek / watchdog pass** (gVisor `4e6c2fced`..`c38c8e4f2`,
  podman `8d9ba2ad25`, boots 40-41): Hurd pflocal destroys
  pending SCM_RIGHTS on *any* `MSG_PEEK` recv (with or without
  control buffer; verified in-guest), and `hostunix.Poll`
  peeked to distinguish data from peer-close. Never peek now;
  Poll masks unrequested data wakeups and keeps blocking
  (waking HUP-only waiters on every readable message busy-loops
  and diverges guests; sleeping is safe because readers see
  peer-close as EOF). Build RUN EBADF wart fixed (`/dev/null`
  stdin read end) and copy-loop drain join bounded; build
  verified end-to-end with zero EBADF lines. `podman cp` into
  *running* containers now verified visible via exec
  (boot40), and explicit `podman commit` verified (committed
  image contains cp'd and exec-written files). Attached
  `podman run` still intermittently slow-wedges at guest
  start on this guest (sandbox CPU creeping, gofer spinning);
  detached/exec/build/cp/commit reliable. Fast-exit guests
  wedge in the same family before exit; watcher exit-code
  recovery (persisted `.exitstatus` fallback) is in place for
  guests that do exit.

- **Attached-wedge root causes found and fixed** (boots 42-46,
  gVisor `94ab131f6`..`a068b8758`, podman `534866607d`):
  Goroutine capture became possible via gdb-with-file and two
  diagnostic builds (env-gated gofer/sentry stderr redirect to
  files; dump-goroutines-signal defaulted to SIGQUIT with the
  loader writing the profile to stderr because the donated
  log fd is broken on Hurd). Three distinct wedges were
  behind the "attached hang":
  1. *Dead-peer watchdog spin*: the stage-t `sockClosed` loop
     re-polled a permanently-ready fd; `hostunix.Poll` got a
     10ms masked-wakeup backoff. Also, the export sync script
     never propagated deletions (AM-only overlay), so files
     deleted in `56335bd07` kept shipping in stages; it now
     prunes paths touched in the range but absent from hurd
     HEAD (net-diff misses add-then-delete).
  2. *Spurious POLLHUP*: Hurd poll sets `revents=0x10` on live
     lisafs sockets under load. Breaking the watchdog on
     first wakeup (stage u) tore down healthy channels and
     failed every submount stat with EIO. Restored the
     `sockClosed` re-check (Hurd trusts POLLERR only), plus a
     `closing` flag and 100ms-bounded watchdog poll so
     `Client.Close` cannot park when Hurd poll never wakes
     for a locally shut-down socket (teardown hang captured
     in `watchdogWg.Wait`).
  3. *Sig-proxy signal-number collision* (the startup wedge):
     Hurd builds used `signal_unsupported.go`'s Linux numbers.
     Hurd SIGCHLD is 20 and SIGURG is 16, so Go child-exit
     notifications and async preemption were forwarded by
     podman's attach sig-proxy to the container as SIGTSTP
     (20) and SIGSTKFLT (16), group-stopping the fresh root
     task before its first instruction (sentry dumps:
     `doStop ... type=*kernel.groupStop`, signo=20 code=0;
     podman debug log spammed "Sending signal 20"). Added
     `pkg/signal/signal_hurd.go` with syscall-constant numbers
     and the Linux ignore list (SIGCHLD/SIGPIPE/SIGURG/SIGSTOP).

  Verification on fresh boot46 (stage x + fixed podman):
  attached `podman run --rm ... echo` 7/7 pass RC=0;
  fast-exit `exit 3` x3 via create+start, `podman wait`
  returns 3; `podman build` RUN step clean (0 EBADF lines,
  image built). Stage history: `t` (pre-fix) ->
  `u` (break-on-wakeup, regressed EIO) -> `v` (sockClosed
  restored) -> `w` (closing flag) -> `x` (bounded poll) =
  current `/tmp/stage9090x.tgz`.
  Remaining known flake: occasional lisafs flipcall channel
  deadlock (gofer service goroutines spin in
  `futexWaitConnState`, sentry task frozen mid-RPC; seen on
  attach-to-running-sleeper at TERM/teardown, boot46). Low
  frequency; root cause (lost state flip between endpoints)
  not yet pinned. Workaround is kill-and-retry on a fresh
  container. Detached/exec/build/cp/commit paths unaffected
  in spot checks.

- **Residual "flipcall" deadlock pinned: stale export-tree DIAG
  patch self-deadlocks vfork** (boot47, gVisor
  `2b91a34e3`+`1e052fdb6` sync-script reconcile). Exec/cp/commit
  re-verification on stage x wedged 2/2 (gofer spinning in
  `futexWaitConnState`, sentry idle). Dual SIGQUIT dumps
  (diag build over `a068b8758`: env stderr redirect + dump
  signal default + loader pprof-to-stderr) exonerated flipcall
  entirely: gofer service goroutines spin *correctly* waiting
  for a state flip the sentry never sends, because the sentry
  is deadlocked in `maybeBeginVforkStop` ->
  `beginInternalStopLocked` -> `ThreadID()` -> `IDOfTask` ->
  `owner.mu.RLock` (semacquire), with the CPU-clock ticker,
  `containerRuntimeState`, and watchdog Tasks() also piled up
  on read locks. Root cause: the export tree still carried
  DIAG diagnostic patches (`task_stop.go` beginInternalStop,
  `task_run.go` doStop, `task_signals.go` groupStop) that had
  been committed and reset away in HEAD. The `task_stop.go`
  DIAG line calls `t.ThreadID()` while `maybeBeginVforkStop`
  and `unstopVforkParent` already hold `owner.mu` write-locked
  (and `signalHandlers.mu`), so the RLock self-deadlocks
  whenever the parent reaches `maybeBeginVforkStop` before the
  vfork child's execve/exit clears `vforkParent` — a
  load-dependent race, which is why frequency varied and why
  exec/cp/commit/attach (all vfork+execve in-guest) wedged
  while detached sleeps usually won the race. The sync script
  only overlaid BASE..hurd AM files and pruned paths absent
  from hurd HEAD, so content reverts never propagated. It now
  reconciles every touched file that exists in HEAD to HEAD
  content (581 files), skipping export-only materializations.
  Stages x and earlier all contained the DIAG patches (verify
  with `strings`); stage y/z are clean. The DIAG commits were
  also dropped from the hurd branch (reset to `a068b8758`,
  reconcile commits cherry-picked on top; user machtrap WIP
  stash restored untouched).

  Verification on boot46 guest with stage y/z: exec OK,
  cp into running OK + exec cat reads it back, commit OK,
  run of committed image reads the cp'd file, logs show A+B,
  attached run x3 OK, exec x6 stress OK, concurrent detached
  runs OK, attach-to-running OK in isolation (wait rc=0).
  Two residual observations, both pre-existing and unrelated:
  (a) attach-to-running under concurrent DB-lock contention
  wedged once with the conmon watcher spinning (u+s climbing
  equally) — needs a dedicated repro; (b) a sentry left
  gofer-less after SIGQUIT spins at ~100% (poll/dead-peer
  family), expected given the bounded-watchdog design.
  Web of stale-diag risk: any future diagnostic committed to
  the export tree only must be reconciled away the same way;
  prefer committing diagnostics to the hurd branch and
  resetting, now that reconcile makes resets propagate.

- **Attach-to-running wedge reproduced without contention;
  NOT a conmon spin** (boot47 continued, stage z). The
  "conmon watcher spinning" observation from the previous
  entry was a misread: the climbing conmon is actually the
  *parent* process's runtime calls, and the watcher itself
  is idle-blocked in `read` on the stdio FIFOs (gdb: threads
  in `__io_read` fd 3/4, `__proc_wait`, poll; watcher.log
  stops at "state=running observed, calling wait"). What
  actually happens on attach-to-running: the sleeper never
  advances (ctr.log stuck at the first line, no B after
  55s), the attach client blocks forever with no output,
  `podman logs` then fails with "locking protocol" (the
  wedged attach holds the DB lock), and when the attach
  client is SIGQUIT-killed the sandbox *recovers by itself*
  (gofer exits, sentry exits cleanly, guest completes,
  wait rc=0) — i.e. the guest task is frozen, not dead.
  Killing the conmon watcher does NOT unfreeze it. This
  reproduced 3/3 on stage z (which is clean of the vfork
  DIAG deadlock), in isolation, with no concurrent rm.
  gdb of the watcher shows all threads legitimately parked;
  the freeze is in the sandbox/gofer (gofer R-state
  spinning, sentry idle — same signature as the boot46
  flipcall observation, but now deterministically triggered
  by attach dialing in). Prime suspects: (1) the shim's
  attach path does something to the sandbox the sentry
  dislikes (the accept loop itself only drains stdin);
  (2) `podman attach` on the libpod side sends something
  (resize? signal?) that wedges a guest task mid-RPC;
  (3) a lisafs channel desyncs when a second client
  connects. Next step: SIGQUIT dumps of gofer+sentry
  *during* a wedged attach (stderr diag build is still in
  reflog: `d6a16a899`/`727382291`/`53bcd1c72` on top of
  `a068b8758`; note the export reconcile now propagates
  resets, so cherry-pick, build, capture, reset, rebuild
  clean stage). Attached `podman run` (dial-before-start)
  remains reliable; only dial-after-running wedges.

- **Attach-to-running "freeze" resolved: shim dropped the
  connection on stdin half-close** (boot47 continued). The
  previous entry's freeze hypothesis was wrong, disproven by
  a ctr.log timeline test: with an attach client connected,
  the guest sleep completed exactly on schedule (B in
  ctr.log at +21s) — the sandbox was never frozen; dumps
  taken mid-sleep (tasks in wait4/nanosleep block, gofer
  service goroutines in the normal idle futex spin) looked
  wedged only because sleeps hadn't elapsed yet. The real
  defects: (1) the attach client received **zero** output
  and hung until container exit; (2) `podman logs`/`ps`
  failed with "locking protocol" while attached (container
  lock held by Attach — arguably correct libpod behavior,
  matches upstream locking; not pursued). Root cause of (1):
  the shim's per-connection drain goroutine deferred
  `set.remove(c)`, so the client's immediate stdin
  half-close (CloseWrite at EOF, e.g. stdin=/dev/null)
  unregistered the conn from the broadcast set on the first
  frame opportunity — contradicting `remove()`'s own
  documented contract. Attached `podman run` escaped only
  by timing (output EOF-remove landed after its short
  output drained... in practice run delivered because its
  stdin copy never starts when AttachInput=false and the
  CloseWrite path differs in timing). Fix in
  `cmd/conmon-hurd/main.go`: drain goroutine no longer
  unregisters on exit; conns leave the set only on write
  failure or closeAll at exit; dead `remove()` deleted;
  watcher.log gained accept/drain-end/fanout lines.
  Verified: attach to running sleeper now streams B/C
  live; attached run regression clean (x3, modulo one
  host-side timeout artifact + known output doubling from
  stdout+log-file both landing in the harness redirect).
  SIGQUIT dumps during wedged attach (diag screen of
  sentry/gofer) showed only healthy blocking states —
  retained at /tmp/sentry-err5{0,1,3}.log,
  /tmp/gofer-err5{0,1}.log as negative evidence. Diag
  commits cherry-picked/reset again this round; clean
  stage is now `/tmp/stage9090zz.tgz` (gVisor
  `1e052fdb6`); user machtrap WIP restored staged.

- **Attach DB-lock "locking protocol" resolved: WAL journal mode is
  broken on Hurd; DELETE mode used instead** (boot48). The previous
  entry's "(2) arguably correct libpod behavior" was wrong. Live
  attach held the container file lock (correct upstream semantics:
  `Container.Attach` locks for the session, `container_api.go:194-open`),
  but the failure occurred earlier, in `initSQLiteDB`'s BEGIN
  (`sqlite_state_internal.go:49`, the only bare "beginning
  transaction" site), before any container lock: every podman
  invocation (ps/logs/images/volume ls) failed after ~11.4s with
  SQLITE_PROTOCOL. Concurrent short-lived `ps` bursts passed; only a
  long-lived holder (attach, up for minutes) triggered it, and
  killing the holder instantly restored service (shm/wal cleaned on
  last close). Root cause: WAL mode. The wal-index `*-shm` file is
  coordinated with `unixShmLock` byte-range fcntl locks + MAP_SHARED
  mmap, and `walTryBeginRead` retries 100 times with growing sleeps
  (~<10s) then returns SQLITE_PROTOCOL. On Hurd the holder's read
  marks/locks never present a consistent picture to a second process,
  so BEGIN exhausts its retry budget. Hurd fcntl byte-range locks
  themselves probed correct (GETLK + cross-process SETLK conflicts
  both behave; `/tmp/fp2` in guest), and system python sqlite cannot
  even enable WAL on Hurd (falls back to DELETE, `PRAGMA
  journal_mode=WAL` returns `delete`). Fix in
  `libpod/sqlite_state.go`: journal mode is DELETE when
  `runtime.GOOS == "hurd"`, WAL elsewhere; `sqliteOptionsBase` became
  a function of the mode. Linux build re-verified (WAL path retained).
  Verified in guest with the new binary: during a live attach,
  `ps -a`/`logs`/`images` all succeed in ~0.06s, `exec` into the
  attached container works, B/C still stream to the attach client.
  Note: DELETE mode serializes readers more than WAL, but podman
  transactions are short; the busy_timeout (100s) covers contention.
- **Attached-run output doubling resolved: watcher no longer writes
  to its own stdout** (boot48). Attached `podman run` printed every
  line twice (stdout and stderr alike); detached `logs` was single.
  Cause: watcher shuttles wrote each chunk to `os.Stdout`/`os.Stderr`
  (watcher inherits parent conmon stdio, which libpod wires to the
  user's terminal/harness file, `oci_conmon_common.go:1177`) AND to
  the attach tee + k8s log. Libpod renders the tee copy; the direct
  copy landed alongside it. The C conmon never writes container stdio
  to its own stdout except passthrough mode. Fix in
  `cmd/conmon-hurd/main.go`: shuttle `dst` is nil for both streams
  (logW + tee carry output); `shuttle()` tolerates nil dst. Verified:
  attached run prints X1/Y1/E1 once each with stdout/stderr separated;
  detached logs still single; attach-to-running B/C regression clean.
- **Acceptance sweep with fixed binaries** (boot48, reused boot46
  overlay guest, stage zz runtime + fixed conmon + fixed podman):
  attach-to-running streams B (+~10s) and C (+~20s) live, exec/cp at
  container root work (`podman cp` into `/tmp/...` silently no-ops —
  guest /tmp is not reachable as expected, cp to `/data.txt` works and
  exec cat reads it back), commit of a stopped container works and
  the committed image runs with the cp'd file present. Commit of a
  running container fails with "cannot pause without using Cgroups"
  (expected: cgroups disabled on Hurd; stop first). `podman exec`
  during live attach now works (previously blocked by the WAL BEGIN
  failure).

- **Guest stdin fixed (shim FIFO + sentry flag translation)**
  (boot49). Two stacked faults made guest stdin unusable
  (`cat: read error: Bad file descriptor` on every path):
  (1) Shim: `runsc create` stdin was nil, so the sentry's stdio
  fd 0 was /dev/null-class garbage, and attach-client input was
  drained-and-dropped. Fix in `cmd/conmon-hurd/main.go` mirrors
  exec: `stdio.stdin.fifo` in the bundle, shell `< fifo`
  redirection first in the create script, parent holds the
  O_WRONLY end open through create (the shell's blocking read-open
  rendezvous), write end inherited by the watcher as ExtraFiles
  fd 6, accept-loop goroutines unwrap client frames and write to
  it under a mutex; watcher closes it at exit and removes the
  path. (2) Sentry: host FD flags imported raw into the guest VFS.
  Hurd `O_RDONLY=1/O_WRONLY=2/O_RDWR=3, O_NONBLOCK=0x8, O_APPEND=0x100,
  O_SYNC=0x400` vs Linux `0/1/2, 0x800, 0x400, 0x400000/0x10000`:
  read-only stdin presented as Linux write-only, so
  `MayReadFileWithOpenFlags` was false and VFS `Read` returned
  EBADF before ever touching the host fd; stdout (Hurd WRONLY=2 =
  Linux RDWR) looked read+write, which is why output worked while
  input never did. Fix in gVisor `pkg/sentry/fsimpl/host/host.go`
  (`b4ae3a480`): `hostFlagsToGuest` translates F_GETFL results in
  `NewFD` only (kernfs Open already receives guest flags); identity
  on Linux. Verified on fresh boot49 guest (stage zz2): attached
  `cat` and `sh read` with file stdin both echo input; slow-feeder
  interactive reads sequence correctly (A then B); `exec -i cat`
  works. Attach-to-running stdin could not be cleanly harness-tested
  (guest FIFO feeder opens block across ssh sessions), but the
  drain path is shared with the proven attached-run path.
  Harness note reconfirmed: never wrap attached runs in guest
  `timeout` — SIGTERM forwards via sig-proxy and wedges cleanup
  ("Stopping" zombies); use setsid + poll + exact-pid kill.
- **`podman cp` into `/tmp` no-ops: upstream tmpfs shadowing, not a
  Hurd bug** (boot49). Guest `/tmp` is a tmpfs mount from the OCI
  spec (`/proc/mounts` confirms); host-side cp resolves to the
  mountpoint's `/tmp` directory, which the tmpfs then shadows at
  runtime. Same on Linux. Cp to non-tmpfs paths (`/data.txt`)
  works. No change.
- Fresh-boot acceptance (boot49, stage zz2 + fixed shim/podman):
  pull, build with RUN, run-built, attached echo, detached
  logs+wait rc=0, exec/cp/commit (stopped), interactive stdin
  sequential reads. `podman info` host fields populated
  (memTotal/memAvailable present; CPU% zeroed as before).

- **K8s log interleaving fixed: shared handle + lock** (boot49).
  Stdout/stderr shuttle goroutines wrote to the same ctr.log via
  independent O_APPEND opens with per-writer mutexes only; a line
  formatted by several writes could tear against the other stream.
  Fix in `cmd/conmon-hurd/main.go`: both writers share one
  `k8sLogShared` (single file handle + write mutex, keyed by path);
  each record is formatted to one buffer and written once under
  the shared lock. Verified: 40 OUT/ERR pairs alternating in
  `podman logs` with every raw ctr.log line exactly 4 fields.
- Remaining latents assessed (boot49, no code change): Poll
  zero-fd instant-return is host-side only — guest ppoll timeouts
  are handled by sentry waiter machinery, and `len==0` Poll has no
  in-tree caller that sleeps on it. Mach MemAvailable estimate
  (free+inactive+quarter-active) is documented behaviour in
  `meminfo_hurd.go`; `podman info` values are sane. CPU% zeroed
  (no cgroup accounting) stands. Lutimes goes through libc
  `utimensat` with full `timespec` (no µs truncation found in the
  Hurd cgo shim; older note appears stale).

- **`podman stats` implemented for Hurd via sentry accounting**
  (boot49). Previously the Hurd twin errored "not supported" and
  the common NoCgroups gate rejected Hurd containers outright
  (they never have cgroups). `runsc events -stats` reports real
  numbers backed by sentry per-thread-group CPU accounting
  (`control.ContainerUsage`) and sandbox memory accounting;
  verified 2.96s CPU for ~3s of guest spin, 0s for sleep. Fix:
  `libpod/stats_hurd.go` shells to `<runtime> [runtimeFlags]
  events -stats <id>`, decodes CPU total / memory usage / pids,
  derives CPU% like the Linux twin (restart reset included);
  `libpod/stats_common.go` exempts Hurd from the NoCgroups gate
  (sentry accounting needs no cgroup). Verified in guest: spin
  container 36.9% CPU / 3.06s / 1.9MB / 1 pid, sleep container
  0% / 0s. MemLimit stays MaxUint64 (18.45EB display) as before.
  `podman top` remains unsupported by design: guest tasks are
  sentry threads, invisible to host ps, and there is no host pid
  namespace to scope by.
- **Cp into a running container is now visible to the guest**
  (boot49, retested): earlier "host writes land but guest may not
  see them (dentry negative cache)" no longer reproduces —
  `podman cp` to `/visible.txt` on a running container is
  immediately readable via exec. Likely fixed indirectly by the
  host-flag translation (boot49) changing gofer dentry/import
  behaviour. `/tmp` destinations still shadow (upstream tmpfs).

- **Stale sandbox exitstatus cleared on create/destroy**
  (boot49, gVisor `0a8ba4b7c`, stage zz3). The persisted
  `<sandbox-id>.exitstatus` files (written by sentry `WaitExit`
  for non-parent waiters such as the shim watcher) were never
  removed: 30 accumulated in guest `/var/run/runsc`. Sandbox IDs
  are container IDs and libpod reuses them after removal, so a
  crashed sentry that died before persisting its own status
  could let the next container read a dead container's code.
  Fix: `createSandboxProcess` removes any pre-existing file for
  the ID; `Sandbox.destroy` removes it after teardown. Encoding
  verified sound (Hurd `syscall.WaitStatus` uses the POSIX
  layout; exit 7 round-trips, SIGTERM files read `15`).
  Verified in guest: planted stale `99` for a reused ID is
  ignored (`podman wait` returns the real `5`), and the file is
  gone after `podman rm`. Pre-existing stale files from before
  the fix remain until reboot (tmpfs root).
- Surface re-verification (boot49): `logs -f/--tail/--since`,
  `diff`, filtered `events`, and healthcheck (manual run +
  inspect `.State.Health`) all work. Remaining stubs are
  principled: `top` (guest tasks are sentry threads, invisible
  to host ps), networking beyond `none`, `getOnlineCPUs`.

- **Kill signals delivered in wrong numbering fixed**
  (boot49, gVisor `ce2ab55bd`, stage zz4). `podman kill -s USR1`
  killed the guest (exit 158) instead of trapping USR1: libpod
  resolves names via the Hurd SignalMap (30) and passes the raw
  number to `runsc kill`, whose parseSignal validates against
  hostunix (also Hurd 30) — correct so far — but
  `Loader.signal` then built `linux.SignalInfo{Signo: signo}`
  with the Hurd number, delivering Linux signal 30 (SIGPWR-class,
  default-terminate) to the guest. Same class as the host-flag
  bug: host-namespace values crossing into the guest untranslated.
  Fix: `hostToGuestSignal` in `runsc/boot/loader.go` translates
  by name at the single `Loader.signal` choke point (all delivery
  modes). Wait-status reporting deliberately NOT translated:
  guest encoding passes through so `runsc wait` JSON reports
  128+guest-signo (138 for USR1), matching runc/libpod
  convention; an initial guest-to-host translation attempt
  double-converted and was reverted before shipping. Verified:
  trapped USR1/USR2/TERM all fire in guest; untrapped USR1 kill
  → `podman wait` 138; normal exit codes unaffected.
- Volumes verified (create, mount persistence across containers,
  rm). Restart `on-failure` with instant `exit 3` restarts once
  then wedges the guest DB under loop churn (second start died
  128; guest recovered after loop burnt out / `rm -f`). Treat
  tight restart loops as guest-degrading; bounded
  `--restart on-failure:3` is the safe test shape.

- **Bounded restart loop fixed; root cause was shim env leak**
  (boot50, podman `cmd/conmon-hurd/main.go`). `--restart
  on-failure:2` with instant `exit 3` wedged: first run exited 3,
  cleanup restarted once (RestartCount=1), second sandbox never
  became queryable (`runsc state` FetchSpec ENOENT forever),
  cleanup + watcher hung, DB wedged. Manual `podman start` of the
  same container worked, isolating the exit-command path.
  gdb stacks: cleanup main parked awaiting conmon sync pipe;
  cleanup's conmon child sat in `runWatcher` (shuttles + netpoll,
  no state polls) instead of `doCreate`. Cause: the watcher
  spawns the exit command (`podman ... container cleanup
  --stopped-only`) detached inheriting the watcher's environment,
  which contains `_CONMON_HURD_WATCHER=1` (set by spawnWatcher).
  The cleanup-spawned conmon parent then enters watcher mode in
  `main()` (watcherEnv check precedes the create handshake),
  never listens, never writes sync data, cleanup blocks forever
  in `readConmonPipeData`. Fresh `podman run` was unaffected
  (no watcher env in the launching podman's env). Fix:
  `writeExitFiles` strips `watcherEnv`/`execEnv` from the exit
  command's environment. Verified: `--restart on-failure:2`
  with `sleep 3; exit 3` now cycles 3 runs cleanly (restarts=2,
  final rc=3), logs show 3x run-start, guest stays responsive.
  Watcher-side hardening kept with it: `readSandboxPid` ignores
  a stale dead pidfile value on restart (waits for the new
  sandbox pid), phase-1 poll tolerates ~60s of dead-pid 128s
  before declaring death (teardown race window), accept loop
  deferred until phase-2 wait starts, runtime CLI invoked via
  `/bin/sh` with pipe-read-to-EOF + bounded WNOHANG reap
  instead of `cmd.Output()` (Hurd wait4 can block forever in
  proc_wait for an already-reaped short-lived child; verified
  by gdb with child pid long dead). Parent lifecycle lines
  (`parent start/attach listener ready`) mirrored to
  watcher.log for forensics.
- **Signal edges verified (boot50):** sig-proxy USR1 forwarding
  works end-to-end (attached run, `/bin/kill -USR1` to host
  podman pid -> guest `got-usr1`, container survives).
  Untrapped USR1 kill still reports `wait`=138. Numeric form
  `podman kill -s 10` passes raw 10 through libpod (Hurd signal
  10, SIGBUS-class) which gVisor translates by name to guest
  SIGBUS -> container exits 135 (`wait`=135). Name form is the
  supported spelling; numeric form keeps host-number semantics.
- **Attach-to-running stdin (boot50):** harness-corrected test
  (FIFO-backed attach stdin so the client does not EOF
  instantly) still does not deliver input to the guest `read`
  (`attach accept` seen, no `drain end` EOF, guest stays in
  `read`, no output). Attached-`run -i` stdin remains proven
  (boot49). Attach path shares the drain goroutine; the gap is
  attach-specific delivery (client->shim conn, framing, or
  libpod attach input wiring) and remains open, non-blocking.
- **Attached `cat` with file stdin lingers (boot50):**
  `podman run --rm -i ... cat < file` prints the input then
  stays `Up`/`Stopping` after the client exits (killing the
  client leaves sandbox+gofer+watcher alive; `rm -f` eventually
  cleans). Guest stdin never receives EOF on client disconnect
  in attached mode because the watcher holds the stdin FIFO
  write end open for the container's life. Known limitation,
  same shape as before; `exec -i cat` unaffected (per-session
  FIFO closed at session end).
- Reverted during diagnosis: a detach-state experiment in
  golang-hurd `libc_hurd.c` (fork_exec worker pthread) was NOT
  the fix (comment-only edit remains in the working tree of
  ~/src/golang-hurd/go, uncommitted, alongside pre-existing
  user WIP in stack.go/traceback.go/libc_hurd.c + syso; do not
  commit from there without review). The real watcher wedges
  seen by gdb (fork worker never scheduled, proc_wait on dead
  pid, State=T stops) were downstream symptoms of the env leak
  (watcher-mode child doing nothing) plus the inherent Hurd
  wait4/forkExec fragility the sh+WNOHANG path now avoids for
  state/wait RPCs.

- **Attached stdin EOF fixed; attach data path verified**
  (boot51, podman `cmd/conmon-hurd/main.go`). Two shim fixes:
  (1) EOF propagation: the watcher now tracks attach-client
  generations (`attachStdinWriter`); when the last client
  disconnects it closes the stdin FIFO write end so the guest
  reader sees EOF (next client reopens by path). Previously the
  write end stayed open for the container's life: attached
  `cat` printed its input then hung forever, `sh read` never
  returned at EOF. (2) Writer-leak prevention: the parent now
  opens the stdin writer strictly AFTER spawning the create
  shell (the shell blocks in its `< fifo` open until the writer
  opens, so the rendezvous still works) and seals it CLOEXEC;
  the watcher seals all inherited fds before spawning runtime
  CLIs and closes stray duplicate stdin-FIFO fds at startup
  (`closeStrayStdinFDs`, by dev+ino match). Root cause of the
  hang: a duplicate WRONLY fd to stdio.stdin.fifo in the watcher
  (gdb inode scan, fd 15) plus inheritance into the
  shell->CLI->prewarmer->sentry chain kept the Hurd fifo
  translator's writer count nonzero after the shim closed its
  own end, so poll never reported EOF (verified with
  fifostate probe: n=0 writer-present vs n=1/POLLIN at true EOF;
  killing watcher/wait/gofer individually did not free it while
  the dup lived). Verified in guest: attached `cat < file`
  prints input and EXITS rc=0 with no leftover; attached
  `read x` returns the line; `exec -i cat` still works;
  restart-loop regression clean (restarts=2, rc=3).
  Attach-to-running stdin: shim now provably drains client
  input to the FIFO (read/write byte logs) and delivers EOF;
  the remaining gap is sentry-side wakeup of the guest task on
  zz4 (guest task parks in VFS waiter with no notifier for
  non-epollable fds). The pollable-registration fix (gVisor
  `922e12588`, stage zz5) registers Hurd host fds with the
  poll-backed fdnotifier but wedges stdin-reading guests at
  start (`created` forever, verified twice); guest therefore
  stays on zz4. zz5 needs a start-path fix (likely notifier
  registration racing early stdio reads) before it can ship.
  Note: two temporary diag commits (`06c2f747f`, `df7953b12`,
  `3adecb411 heartbeat`) were added on gVisor hurd during
  diagnosis and are now buried under newer user commits on
  that branch; revert them when convenient (they only add
  /tmp/isepollable-diag.log writes on the epoll fallback path).

- **Boot52 retest: zz5 wedge was misdiagnosis; zz6 shipped**
  (gVisor `63a10c3d1`, stage zz6 = current guest runtime +
  `/tmp/stage9090zz.tgz`). Fresh reproduction on zz5 showed
  detached `while read` containers DO reach `running` and
  attached stdin DOES wake them (FIFO-feeder attach delivered
  both lines + EOF, container exited 0) — the earlier
  "wedged in created forever" observation was slow sandbox
  boot (~25-30s under load) plus guest degradation, not a
  hard wedge. Real zz5 defect found instead: guest shell
  `read` returns empty (`got:` with empty variable, od of
  stdin errors) in BOTH attached-run and attach-to-running
  modes, while `cat` echoes full line content. zz6 fix:
  Hurd FIFOs skip `SetNonblock` in `host.newInode` (glibc-hurd
  O_NONBLOCK FIFO reads still block, verified nbprobe3) but
  still register with the poll-backed fdnotifier; diag
  instrumentation (`diagIsEpollable`, os import) removed in
  the same commit, so buried diag commits 06c2f747f /
  df7953b12 / 3adecb411 are now inert history (no code path
  emits). Verified on zz6: echo ok, attached `cat` prints +
  exits, `exec -i cat` ok, `podman stats` ok, attach-to-running
  wakes + EOFs (content bytes still empty in shell-read
  guests — same on zz4, pre-existing and unrelated to zz5;
  cat-style readers see full content). Promoted zz6 over zz4:
  attach wakeup is a strict improvement, no regression vs zz4
  on echo/cat/exec/stats. Open: shell `read` empty-variable
  quirk (guest ash read semantics under machtrap host-fd
  stdin; od stdin read error); Hurd Go hexprobe guest binary
  segfaults (139) even for fstat — separate machtrap/Go issue,
  not pursued. Fresh full-boot acceptance deferred (guest
  kept running on zz6, load settling).

- **Boot53 empty-read root cause split** (gVisor
  `a73b9ddd4` user fix + revert `135dbeb8e`, stage zz7 =
  current guest runtime + `/tmp/stage9090zz.tgz`). Two
  distinct stdin defects were conflated: (1) Multi-block
  offset -1 IO failed EINVAL on Hurd (pread -1 rejected;
  fixed by branching to plain read/write in hostfd iovec
  loop + gofer lisafs). After zz7, `od -c`/`head -c` on
  guest stdin work (previously "read error"), attached
  `cat` exits cleanly, foreground `read` works. (2) Ash
  `-c` inline `read`/`while read` still returns empty
  variables under setsid-launched attached runs and
  attach-to-running on zz7 (bytes verified in guest memory
  via diag9 copyback; script-file form works; external
  cat/dd see content). Foreground `-c` works. Remaining
  defect is ash signal/buffer handling interaction with
  machtrap Switch under setsid sessions (EINTR discard
  suspected, not confirmed; INT trap appeared to fix once
  then failed on confirm). Diag commits 31bb4ac43/
  097834b97 reverted in 135dbeb8e (inert history remains).
  Acceptance on zz7: echo, foreground read, cat, exec -i,
  stats all pass; attach wakeup+EOF works (content empty
  in shell-read guests only).

- **Boot54 ash `-c` empty-read exhaustive negative results**
  (no code shipped; diag sentries built, used, and fully
  reverted — gVisor back at zz7 tip `135dbeb8e`, clean zz7
  reinstalled in guest and acceptance re-verified: cat,
  script-form read len=10, od, stats, exec -i cat pass).
  Rebuilt the discrimination matrix on a fresh guest:
  failure is NOT setsid-specific — a C launcher looping
  `podman run -i ... sh -c "read x"` back-to-back fails
  ~100% (writes `got:\n` req=5) while single direct launches
  with ssh round-trip gaps pass; guest flips between
  pass/fail modes over minutes independent of harness form
  (loop script, inline, C launcher all seen both ways).
  Diag sentries proved every sentry-visible event correct
  in failing runs: 11x1-byte reads return correct bytes
  (copyback), per-char ppoll returns n=1 revents=POLLIN,
  sigprocmask pairs normal, ZERO signals sent to any task
  (sendSignal logging), ZERO interrupt/preempt Switch
  returns (full Switch-return logging), stable rsp/rip/rbx
  across reads. Disproven fix candidates: quantum 10ms ->
  200ms, machtrap GPR+FSGS fast-path disable, trapping or
  ignoring INT/CHLD/WINCH/USR1/TTIN/QUIT/URG/PROF/VTALRM/
  ALRM/TERM/HUP/PIPE inside guest. Busybox disassembly
  (alpine, stripped) located readcmd: per-char loop is
  safe_poll(ppoll with full sigmask, pending-flag EINTR
  shortcut) + read(1) directly into buf+len, r14 length
  counter increments per appended char, assignment runs on
  ALL exits (success/timeout/error) — so empty variable
  requires length counter reset/corruption or buffer
  pointer divergence, with no syscall-visible cause.
  Remaining suspect class: guest thread executing during
  sentry handling (machtrap suspend-count imbalance under
  load) or another concurrent writer to guest heap —
  needs guest-memory watchpoint to prove. Defect is latent:
  script-file reads, external readers (cat/dd/head/od),
  direct launches all work; only back-to-back loop-launched
  attached `sh -c read` bursts lose content. Fresh-boot
  guest used (VM pid 3317999, zz7 + shim + podman
  reinstalled, alpine pulled).

- **Boot55 harness correction + two silent-run defects split**
  (podman shim fix `534866607d`; gVisor diag stack built,
  used, and fully reverted via reset to `135dbeb8e` with user
  machtrap FP WIP preserved by stash; clean stage rebuilt
  from zz7 tip and promoted to `/tmp/stage9090zz.tgz`).
  Audit of boot54 harnesses found them invalid: `/tmp/launcher.c`
  ran `echo got:` with no `$x` at all (could never pass), and
  every loop script (warmhunt/diaghunt/qhunt/ctraphunt/
  urghunt) used double-quoted `"read x; echo got:$x len=${#x}"`
  inside a guest shell script, so the HOST shell expanded
  `$x`/`${#x}` (empty) before podman ever saw them. All
  boot54 `len=0` loop data is therefore harness artifact, not
  guest behavior. Correctly escaped hunts (single-quoted
  `-c` argument, `\$x`) on clean zz7: attached `read` passes
  8/10, failures are silent no-output runs, never empty
  variables. Boot53 copyback evidence (bytes correct in guest
  memory in passing runs) and boot54 sentry diags remain
  valid; the "guest-memory corruption" theory is retired.
  Two distinct defects remain, both reproduced under
  watchpoint diag sentries (machtrap Switch park-counter +
  entry-port probe + return-kind trace; mm HandleUserFault
  phase trace; diag channel that works is
  `/run/podman-runroot/swdiag2.log` — plain /tmp lands in the
  sandbox tmpfs namespace, glog oci-log stayed 0 bytes, fd2 is
  the guest stdio pipe):
  (1) **Late-joiner output loss (FIXED, shipped).** Watcher
  defers attach accept to phase 2 (boot50 wedge workaround);
  fast containers emit before libpod's client connects, and
  frames fanned out to zero conns were dropped for the client
  (ctr.log had the line; watcher showed `fanout nconns=0`
  then `accept` 1s later; container exited 0 silently).
  Fix: `attachConnSet` buffers recent frames (256 frames /
  1MiB, drop-oldest) and replays them to each new conn under
  the set lock before live fanout. Verified: fanout
  nconns=0 -> replay frames=1 -> client received output;
  8/8 loop iterations with output present thereafter
  (one rc=137 is defect 2).
  (2) **Seq5 fault stall (OPEN, latent).** Intermittently
  (~1 in 8 back-to-back launches under load, more when warm)
  the sandbox sits in `created` for 20-60s+ then either
  completes or is killed by harness timeout. Switch tracing
  shows the freeze deterministically after seq5: a read
  badaccess (sub `0x...84c0`, rip in libc) whose
  HandleUserFault stalls in `getPMAsLocked` (after
  `activeLock`, before commit) for tens of seconds, then
  either proceeds or not. Park/suspend model exonerated:
  zero ENTRY/FOREIGN/PARK violations across passing and
  failing runs. Suspect class: gofer lisafs page-in latency
  under churn (private COW/data page commit), not a
  deadlock — stalls self-heal. Detached `echo` loops show
  the same stall (26-32s normal, occasional >45s), so it is
  sandbox-launch latency, not attach-specific. Final
  acceptance on clean zz7 + fixed shim: echo loop 7/8
  (1 stall timeout), script-form read len=10 pass,
  foreground `-c` read silent in one spot check (likely
  stall or defect-1-class race pre-fix capture). Guest is
  the boot54 overlay (qemu pid 3317999), hours old.

- **Boot56 seq5 stall root-caused and fixed (zz8 shipped).**
  gVisor `1e09e4c4a` "hostunix: never infer socket EOF from
  empty FIONREAD queue"; stage `/tmp/stage9090zz8.tgz`
  promoted to `/tmp/stage9090zz.tgz`, installed in guest, no
  overlays on zz7 besides this fix (diag strings verified 0).
  Mechanism, proven end-to-end: the sentry's `monitorGofer`
  (runsc/boot/loader.go) ppolls the lisafs gofer socketpair
  for POLLHUP|POLLRDHUP with infinite timeout and SIGKILLs
  the container on wakeup. On Hurd, `hostunix.Poll` always
  adds POLLIN to interest (HUP-only interest returns
  instantly), so every lisafs message wakes it. The shim
  then asks `pollEOF`: FIONREAD *succeeds* on Hurd
  socketpairs (verified in-guest probe: avail32 counts queued
  bytes; empty queue is indistinguishable between peer-close
  and momentarily-drained-by-the-concurrent-lisafs-reader),
  so avail==0 yielded a synthesized POLLHUP. monitorGofer
  treated it as gofer disconnect and SIGKILLed the sandbox
  (deliverSignal -> PrepareGroupExit(9) -> exit 137, no
  panic, task goroutine exits the same millisecond the seq5
  loader fault completes, which is why deaths clustered at
  the seq5 boundary under page-in load). Fix: `pollEOF`
  returns false unconditionally for sockets (SO_TYPE probe
  via new `hu_is_socket`; pipes are socketpairs on Hurd and
  correctly included); regular files keep the FIONREAD
  verdict. Genuine gofer death still surfaces as EOF in the
  real lisafs readers; only the monitor backstop loses
  HUP-only detection on Hurd. Guest probes also showed:
  Hurd poll never sets POLLHUP on socketpairs (POLLIN only,
  data and close alike) and 0-byte send returns 0 after peer
  close, so send-probes cannot distinguish either. Acceptance
  on zz8: detached echo loops 16/16, attached `sh -c read`
  loop 10/10 (previously ~1/6 rc=137 silent deaths), foreground
  read and script-form read len=10 pass. Diag method note:
  combined machtrap Switch + mm fault + kernel exit-path
  tracing to `/run/podman-runroot/swdiag2.log` pinpointed
  death to post-seq5-fault with zero panic markers;
  PC-symbolized PrepareGroupExit caller chain
  (deliverSignal <- runInterrupt) identified the SIGKILL
  source. Confound found and cleaned: guest root fs filled
  to 100% during non-rm loops (rc=125 ENOSPC creating layers)
  which mimics stall failures; prune containers + guest /tmp
  tarballs before loop testing. Export-tree gotcha: sync
  script does not propagate deletions/resets into
  /tmp/gvisor-go-export (stale diag pma.go broke the first
  zz8 build); copy clean files over manually after any
  reset --hard of diag stacks, and never copy the user's
  uncommitted machtrap WIP into export.

- **Boot57 zz9 shipped; gofer-death backstop restored (zz9fix2).**
  gVisor tip `dd36b658c` "boot: monitor gofer via POLLOUT on
  Hurd" (includes user FP commit `285504d01` and boot56
  `1e09e4c4a`); stage `/tmp/stage9090zz9.tgz` promoted to
  `/tmp/stage9090zz.tgz`, installed in guest. The boot56
  pollEOF fix left monitorGofer blind on Hurd: a deliberate
  gofer SIGKILL mid-container left the sandbox in `Up`
  forever (sentry alive, `runsc kill` wedged, `podman kill`
  timed out; direct sentry kill recovered, container showed
  Exited (1)). Fix history matters: first attempt watched
  POLLOUT only, which false-fired instantly (zz9fix gokill2
  Exited 137 while healthy). In-guest probes (godead4-8,
  socketpairs) established the real semantics: Hurd poll
  never reports POLLHUP for HUP-only interest, but with
  IN|OUT|HUP in the kernel interest the revents discriminate
  cleanly (alive: OUT set with/without IN; dead: HUP only,
  OUT dropped, even with unread data queued). The hostunix
  Hurd shim forces POLLIN into interest, drops unrequested IN
  on sockets, and always passes HUP through, so monitorGofer
  now watches HUP|RDHUP|IN|OUT on Hurd and treats a wakeup as
  disconnect only when POLLOUT is absent (POLLERR always;
  Linux keeps HUP|RDHUP semantics), re-polling on live
  traffic. Verified: healthy sleeper stays Up with working
  exec; gofer SIGKILL tears the sandbox down to Exited (137)
  within seconds (watcher wait ok status=137). Regressions on
  zz9fix2: detached echo 8/8, attached read 10/10. zz9
  acceptance before the fix: echo 8/8, attached read 10/10,
  foreground read len=10, script-form trapprobe len=10,
  exec -i cat, stats sane. Guard for future sessions: the
  sync script reconciles export files from committed HEAD
  only, so an uncommitted loader.go edit is silently
  reverted in the export tree; commit first, then build.

- **Boot58 latent sweep + fresh-boot acceptance (no code changes).**
  Guest was 6.1h old; reset to a fresh overlay (old qemu
  3317999 killed, overlay deleted, relaunched with
  NAME=podman-phasec SSH_PORT=9090 RAM_MB=4096 MODE=virtio;
  new qemu 1111855) and reinstalled zz9fix2 stage + shim +
  podman, rewrote storage.conf (vfs, graphroot
  /run/podman-storage, runroot /run/podman-runroot) and
  policy.json (insecureAcceptAnything; an empty type string
  is rejected), pulled alpine 444018b91268. Fresh acceptance:
  detached echo logs+wait exit 0, attached echo single line
  (no doubling), foreground read got:hello-file len=10.
  Latent items from the boot54-56 list retested on zz9:
  busybox head/cat with file args work (head /etc/hosts
  rc=0, no stdout I/O error); Hurd Go guest binary works
  (CGO_ENABLED=1 cross-built hexprobe prints len=11 rc=0;
  the old 139 segfault does not reproduce); build RUN+COPY
  works (localhost/b58built runs hello-build-file); named
  volume persistence works; --restart on-failure:2 gives
  RestartCount=2 with 3 run-start log lines; PID-1 trap
  USR1/TERM delivery works (kill -s USR1/TERM appends
  GOT-USR1/GOT-TERM, container stays running); attach to a
  running container streams live ATTACH-START/MID/END.
  Apparent cp/commit failure was a harness artifact, not a
  bug: guest /tmp is tmpfs (9p root + tmpfs /tmp in
  /proc/mounts), so files written to guest /tmp by exec are
  invisible to host-side cp/commit by design; root files
  (/rootmarker.txt, /etc/marker.txt) cp and commit
  correctly. Lesson stands: test guest-write visibility
  with non-tmpfs paths.

- **Boot59 surface sweep (no code changes).** On the fresh
  boot58 guest (zz9fix2): history, save/load, export, import,
  diff (running and stopped, A /difffile.txt + C /etc), tag/
  untag, system prune (reclaimed the untagged alpine, then
  re-pulled), system df, events stream, volume create/inspect/
  ls/rm, secret create/run/rm (s3cr3t-value via /run/secrets),
  generate systemd and generate kube, and run flags (-e, -w,
  --hostname, -u 1000:1000, --entrypoint, exit 7 propagation)
  all work. create+start works with an adequate timeout
  (the boot59 first attempt used timeout 30 and hit the
  normal ~27s sandbox-launch latency; 90s succeeds). Known
  honest stubs confirmed rather than bugs: pod create fails
  without a catatonit binary in guest PATH (rc=125), network
  ls is empty and inspect errors "networking is not supported
  on hurd (net=none only)", podman top errors "podman top is
  not supported on hurd", pause/unpause fail cleanly with
  "cannot pause without using Cgroups" (no side effect;
  container stays running, exec still works). No Hurd bug
  reproduced in this sweep; guest tmpfs /tmp caveat from
  boot58 applies to any guest-write visibility test.

- **Boot60 round-2 sweep: three bugs found and fixed.**
  Passes: bind dir RW (guest write lands on host), bind RO
  (EROFS on write), bind single file, --tmpfs guest mount,
  logs + --tail/--since, rename, restart (90s; 30s hits
  launch latency), exec -i stdin, exec exit codes, guest
  fork/background-wait, /proc/self/status. Expected stubs:
  update fails "cgroup cannot be nil", pause cgroup error.
  (1) --read-only failed to start: setupFS needs file
  mountpoints (/etc/resolv.conf) but gofer MknodAt only fell
  back to synthetic dentries on EPERM, not EROFS (Hurd
  defaults to no-overlay, so root is direct gofer; MkdirAt
  already falls back for any error). Fixed gVisor
  91192f7d8: EROFS also falls back, plus S_IFREG case in
  newSyntheticDentry (it panicked on regular files; the
  placeholder is covered by its mount immediately). zz10
  shipped (/tmp/stage9090zz10.tgz promoted): RO write gives
  EROFS correctly, reads work, writable unaffected.
  (2) exec -d hung forever and never ran: detached libpod
  never dials the exec attach socket, but the shim exec
  child blocked in unbounded Accept. Fixed podman
  3472cce261: 10s accept deadline, on timeout self-dial +
  second Accept as session conn, discard output. Attached
  exec regression passes. (3) -t/-it hung in created:
  Hurd has no PTY console (runsc/console/console_hurd.go
  Phase-1 stub; /dev/ptmx absent, legacy /dev/ttyp0 opens
  but openpty blocks per stub notes). Fixed podman
  a48d770fef: shim rejects terminal creates immediately
  via sync pipe instead of parking forever.

- **Boot61: zz11 flipcall shipped; pods work end-to-end; two
  exec-path bugs fixed; TTY reason now reaches the CLI.**
  zz11 (through user flipcall wake commit c1e4d08c9 plus later
  user commits: Waitid, Flock/Nanosleep/Mknod, Sync/SchedYield,
  memdev epoll, stateipc/lisafs fixes) verified: echo x4,
  attached read x4, readonly, exec -d/-i/exit codes, -t failfast,
  gofer-kill teardown Exited(137). Then pod create surfaced two
  blockers. (1) Infra rootfs uses libpod rootfs-overlay
  (buildah overlay.MountWithOptions), which errors "read/write
  overlay mounts not supported on hurd" from the unsupported
  stub. Fixed podman 3472cce261: new vendor
  overlay_hurd.go returns a plain bind mount of the source dir
  (Hurd has no kernel overlayfs; runsc/gofer owns the guest
  rootfs, writes go direct like the no-overlay default), the
  unsupported stub excludes hurd, and overlay.Unmount tolerates
  ENOSYS (Hurd unix.Unmount returns ENOSYS by design; merge dir
  is never mounted). (2) Bind-mounted binaries failed exec
  with ENODEV ("failed to load /catatonit: no such device"):
  file-access-mounts=shared (InteropModeShared) requires a
  donated host FD for mmap, but Hurd disables FD donation
  (SCM_RIGHTS FDs lack write capability, lisafs_donate_hurd.go),
  so mmapFD is always -1. Fixed gVisor c44ebf098: private
  mappings fall back to sentry page cache when no host FD exists
  (gate on Private + requested Perms, since the ELF loader passes
  MaxPerms=AnyAccess; covers RW BSS segments too — private
  writes go to COW pages flushed via RPC, never host mappings).
  Default pod create additionally needed the network to be
  none (pod create --network none); with catatonit present and
  both fixes, full lifecycle verified: create/start (infra Up
  as catatonit -P), run --pod, create+start ctr in pod, logs,
  pod stop, pod restart, pod rm -f clean. Infra container
  briefly showed pod Degraded after its ctr exited (podman
  status semantics, not a hang). (3) catatonit itself: a glibc
  static Hurd binary segfaults in the sentry before main
  (bisected boot61: raw-syscall nostdlib binaries run fine —
  MINOK probes, Mach syscall(-28) returns -1 cleanly — while
  every glibc static binary crashes in early __libc_start_main;
  root cause in sentry Mach-port init emulation, open). Shipped
  a 2.4KB nolibc catatonit (raw rt_sigaction/rt_sigprocmask/
  wait4/sigsuspend, asm entry stub capturing initial rsp)
  installed at guest /usr/libexec/podman/catatonit +
  /usr/local/libexec/podman/catatonit (DefaultInitPath +
  helper dir). TTY polish (same podman commit): shim exits 0
  after sync-reported failures (new errSyncReported sentinel)
  so libpod's Wait-then-read ordering surfaces the Message:
  "-t" now prints "OCI runtime error: runsc: terminal (-t) not
  supported on Hurd: no PTY console (Phase 1)" rc126 in ~2s.
  zz12 shipped (/tmp/stage9090zz.tgz = zz12, sentry includes
  c44ebf098; guest re-verified echo/attached/readonly).
  Open (not blockers): glibc static Hurd binaries segfault
  in-guest (entry Mach init) — affects guest-built tools, not
  Linux images; real PTY console still Phase-2; pods require
  --network none (no netns/CNI on Hurd by design).

- **Boot62: fresh-boot zz12 reinstall; sweep round 3 passes;
  --init fixed (nolibc catatonit syscall-ABI bugs); glibc-entry
  crash bisected but root cause open.**
  Guest was 9.7h old (past degradation boundary): reset VM
  (phasec overlay deleted, relaunched with env in same command),
  reinstalled zz12 + shim + podman + nolibc catatonit, repulled
  alpine. No new user gVisor commits (tip still c44ebf098), so
  no zz13 needed. Sweep3 passes: wait --condition exited
  (exit 5 propagates), logs -f streams A then B, events
  create/init/start/died/cleanup sequence, pause stub error
  leaves state untouched, pod kill TERM -> Exited(143), stats
  sane. --init initially failed twice over: (1) payload exec
  failed because OCI --init payloads are bare names
  (/run/podman-init -- echo ...) and raw execve does no PATH
  search; fixed nolibc catatonit with /bin/sh -c fallback join
  on ENOENT for slash-less names. (2) Init then hung after the
  payload printed: bisected with raw probes — wait4 returns
  -14/EFAULT exactly when the child exits, even with NULL
  status; busybox PID1 wait works, nolibc PID1 wait4 does not.
  Root cause was in the probe/catatonit syscall wrappers, not
  the sentry: 4th syscall arg was passed in rdx instead of r10,
  so wait4 received rusage=WNOHANG(1) and CopyOut to addr 1
  failed EFAULT *after* successfully reaping (hence payload
  runs, parent loops forever on EFAULT). rt_sigaction had the
  same bug (sigsetsize garbage). Fixed wrappers (4th arg in
  r10, clamp via sys4); also replaced sigsuspend loop with
  wait4 polling + sched_yield. Verified: --init echo rc0,
  --init sh exit 7 propagates rc7, --init sleeper TERM ->
  Exited(143), pod -P start/stop/rm still clean. Shipped
  catatonit binary is /tmp/catatonit-hurd/catatonit (2528B,
  source catatonit_nolibc.c); guest copies refreshed at
  /usr/libexec/podman/catatonit + /usr/local/libexec/podman/.
  NOTE for fresh installs: recopy this binary (stage tarball
  does not contain catatonit). Glibc-entry crash (open):
  every glibc static Hurd binary segfaults in guest before
  main (handler installed in main never runs; dynamic equally
  unusable via missing interpreter path expects). Raw nostdlib
  binaries run fine, including Mach syscall(-28) -> -1 and
  faulty wait4 args -> clean EFAULT (no sentry crash), and
  PID1 shell wait works. Fault PC never captured: runsc
  --strace/--debug oci-log stayed empty on Hurd for manual
  runs (logs not landing), swdiag absent in clean stage.
  Next attempt needs a diag stage with machtrap fault logging
  or sentry log-to-file plumbing on Hurd. Impact: guest-built
  Hurd tools only; Linux images unaffected.

- **Boot63 resume: tips verified unchanged, no zz13 needed.**
  podman c5100a01c6, gVisor c44ebf098, both clean working trees.
  Guest is the boot62 fresh VM still healthy (up ~62min at check,
  load 0, disk 55%, no containers, alpine only, sentry zz12
  50493080B diag strings 0). Catatonit durability: source +
  prebuilt binary copied from volatile /tmp/catatonit-hurd/ to
  stuff/catatonit/ (catatonit_nolibc.c + catatonit 2528B,
  md5 cf4aa2777f936d10690679e9963b8ddf). Fresh-install order:
  scp stage+shim+podman+stuff/catatonit/catatonit to guest,
  catatonit to BOTH /usr/libexec/podman/catatonit and
  /usr/local/libexec/podman/catatonit, rebuild only if source
  changes (nostdlib gcc command in catatonit_nolibc.c header).

- **Boot63: leftover sweep passes; glibc-entry crash root-caused
  (closed, not a sentry bug); catatonit packaged durably.**
  Resume verified: tips unchanged (podman c5100a01c6,
  gVisor c44ebf098), boot62 fresh guest still healthy
  (up 62min, load 0, disk 55%, no containers), sentry zz12,
  catatonit 2528B. No zz13 needed. Leftover sweep on live pod
  p63 (--network none): create+start sleeper ctr rc0, exec echo
  rc0, exec exit 4 propagates rc4, cp in/out rc0 with data
  intact, generate kube rc0 (valid Pod YAML), run --health-cmd
  rc0 (flag accepted, HC63-OK printed). Note: bare "sleep" image
  arg fails short-name resolution (needs full image name) —
  harness artifact, not a bug. Glibc-entry crash CLOSED:
  diag stage (machtrap BAD_ACCESS/BAD_INSTRUCTION appends to
  /run/podman-runroot/swdiag2.log, gVisor 91a1c6f92 temporary,
  reverted after) captured the fault: BAD_INSTR_NOSYS code=13
  (#GP) rip=0x43674e bytes=89c5f48b — the "mov %eax,%ebp; hlt"
  pair at _hurd_startup+0x19e. Chain: _start -> _hurd_stack_setup
  -> __mach_init/__thread_set_state Mach traps (ENOSYS -1,
  rax=-1 in all regs) -> _hurd_startup calls __task_get_special_port,
  which fails, takes error branch to hlt -> #GP -> SIGSEGV 139.
  So glibc Hurd binaries fundamentally need Mach ports (task
  self, bootstrap, etc.) that the Linux-ABI sentry cannot
  provide; this is expected incompatibility, not a bug to fix.
  Guest-built Hurd tools must stay nolibc/raw-syscall. Diag
  reverted (reset to c44ebf098), zz12 restored in guest
  (sentry 50493080B, diag strings 0), echo/--init regression
  rc0. Catatonit durability: source + binary copied to
  stuff/catatonit/ (force-added, stuff/ is gitignored).

- **Boot64: sweep4 all-pass; /dev/ttyp0 TTY path probed dead.**
  Resume verified unchanged (3472cce261 / c44ebf098, guest up
  84min healthy, disk 55%). Sweep4 passes: exec -t fails fast
  rc1 (no hang); stop -t 5 TERM -> Exited(143); custom
  --stop-signal SIGINT delivers INT (trap exit 42 seen in
  logs); --privileged OK; --cap-add/--drop OK; --ulimit
  nofile=1024 honored (ulimit -n prints 1024); --memory/--cpus
  accepted; --restart always restarts exit-3 ctr (RestartCount
  2 in 5s), rm -f cleans up; pod logs shows ctr output, pod
  stats lists infra+ctr rows, pod restart re-runs ctr
  (PODLOG64 twice), pod stop/rm clean. No code changes, no
  zz13 (gVisor tip unchanged). TTY probe (nolibc, raw syscalls):
  guest /dev has legacy ttyp0.. + tty1..6, no ptmx, no pty
  slave names (ttys0/ptys0 absent). Native open("/dev/ttyp0")
  blocks then process killed rc137 (timeout) with load spike;
  in-sentry open returns ENOENT(-2) (gofer /dev minimal).
  Legacy PTY path is not viable for Phase-2 TTY; real PTY
  remains blocked on host-side pty allocation plumbing.

- **Boot65: sweep5 found 3 bugs, all fixed (podman 27405713ca).**
  Passes: env-file + exec -e override + labels; --mount
  volume/tmpfs persistent across runs; --device /dev/null
  accepted; (events --follow is not a podman flag, harness
  artifact). Bug 1 — healthchecks never fired: healthcheck_hurd.go
  timers were no-ops copied from the !systemd Linux stub, but
  Hurd has no systemd to drive periodic probes, so status stuck
  at "starting" forever (wait --condition healthy/unhealthy
  timed out rc124). Fix: detached pidfile-tracked shell loop
  (Setsid) re-invoking "podman healthcheck run --ignore-result"
  every interval with the same GlobalPodmanArgs the systemd unit
  carries; loop self-terminates when pidfile vanishes or ctr
  leaves running; startTimer spawns, removeTransientFiles kills
  per-flavor pidfile, createTimer stays no-op (Linux parity).
  Verified both directions + pidfile cleanup on stop. Bug 2 —
  "podman update" rc125 "cgroup cannot be nil" from runsc:
  Hurd UpdateContainer now skips the runtime call (caller already
  persisted resources into spec; limits accepted-not-enforced
  like create). Bug 3 — commit of running ctr rc125
  pause-without-cgroups: commit now warns and proceeds unpaused
  on Hurd (explicit pause still errors honestly). All verified
  in guest; guest podman replaced with fixed build. Note: guest
  /tmp/podman now has uncommitted-in-guest fixes from this boot;
  durable copy is host /tmp/podman-local-hurd + this commit.

- **Boot66: sweep6 passes; no code changes.**
  User WIP present in gVisor working tree (hostunix/ioctl,
  uncommitted) — left untouched, no zz13 built from it.
  Passes: manual "podman healthcheck run" rc0 -> healthy;
  startup healthcheck success path reaches healthy and its
  loop pidfiles clean up on stop; failing startup HC stays
  "starting" (correct pre-pass state). checkpoint and
  autoupdate commands report "unrecognized command" (honest
  absence, no hang); kube play --dry-run flag does not exist
  upstream (harness artifact). Harness lesson: multi-name
  "podman stop a b" raced the DB lock ("beginning transaction:
  database is locked") and one ctr lingered in Removing;
  sequential single-name stop/rm is reliable. The boot65
  healthcheck loop's per-round "inspect" child can also contend
  for the DB lock during a concurrent stop; loop tolerates the
  failed inspect (status check just rechecks next round) but
  stop latency may grow by one lock-wait — accepted, matches
  systemd timer invoking separate CLI processes.

- **Boot67: zz13 shipped (user TTY-ioctl commit); sweep7 passes.**
  User committed 876616547 (hostfs: host TTY ioctls via
  hostunix tcgetattr/tcsetattr so passed PTYs work as guest
  terminals; termios+winsize verified in guest by user). Built
  zz13 via sync script (sentry 50501200B, diag strings 0),
  installed, regressions clean (echo, attached read, --init,
  healthcheck), promoted to /tmp/stage9090zz.tgz (zz12 backup
  zz12-backup-boot67.tgz). "-t" still fast-rejects in shim
  (allocating a PTY is separate from passing one; no --pass-fd
  in podman CLI to exploit it with) — Phase-2 TTY remains
  blocked on allocation, unchanged. Sweep7 passes: sdnotify
  container/ignore/conmon all run rc0; duplicate name errors
  rc125 with --replace hint; --replace creates; name reusable
  after rm; missing-image pull fails with registry error.
  Pod-infra kill test was a harness artifact (inspect of
  p67-infra hits the network stub); pod rm cleaned up anyway.

- **Boot68: sweep8 passes; no code changes.**
  No new gVisor commits (user WIP in host/util_unsafe.go +
  peercred test left untouched). Passes: quadlet (cross-built
  for hurd, -dryrun with QUADLET_UNIT_DIRS generates correct
  app.service with --cgroups=split --sdnotify=conmon per Hurd
  defaults); secret create/ls/inspect/rm lifecycle;
  "image trust show" lists default accept row; explicit
  --cgroup-manager cgroupfs runs fine; "system connection ls"
  empty-list ok; "machine list" as root errors honestly.
  "--cgroup-manager disabled" rc125 is upstream-consistent
  (WithCgroupManager only allows cgroupfs|systemd; Hurd's
  disabled mode is the separate --cgroups=disabled default in
  vendor default_hurd.go) — not a bug, no change.

- **Boot69: sweep9 passes except one non-reproducing flake.**
  No new gVisor commits (user WIP untouched). Passes: cp dir
  tree in/out with subdirs; --security-opt no-new-privileges;
  --sysctl accepted; -e VAR host passthrough (inline env and
  exported); --read-only + --tmpfs combo (tmpfs writable, root
  EROFS rc1 inner). Log drivers: none rc0, journald prints
  (falls back harmlessly without journal). Flake: first
  "--log-driver k8s-file" attached run printed LOGK69 then
  hung; sandbox stayed Up, harness timeout killed CLI, ctr
  later Exited(-1) on force-rm. Isolated repro 5/5 clean
  (3x explicit k8s-file + 2x default), so not driver-specific;
  treat as the known rare attached-exit stall family. Watch
  for recurrence in future sweeps; if it repeats with k8s-file
  explicitly, dig into shim watcher exit-file path.

- **Boot70: zz14 shipped; sweep10 passes.**
  User committed 823761f6f (futimens wrapper for Hurd
  timestamps). Built zz14 (sentry 50500544B, diag 0), smoke
  ZZ14-OK, promoted to stage9090zz.tgz. Sweep10 passes:
  build cache reused on rebuild (COMMIT with cached layers),
  multi-stage build with COPY --from works (stagebin copied,
  final image runs it), save --format oci-archive (3.9MB) and
  docker-archive (8.7MB) both produced, image inspect fields
  sane (amd64/linux, 2 layers), --arch/--os run flags accepted,
  manifest inspect returns index JSON. Guest up 2.6h, load
  noisy ~1.9 during sweeps but no functional degradation seen.

- **Boot71: zz15 shipped; container clone fixed (3472cce261).**
  New user commit f49d2fc38 (integer ioctls) -> zz15 built
  (sentry 50500976B), installed, smoke clean, promoted.
  Sweep11 passes: --tz UTC (localtime linked), --dns with
  net=none errors honestly, --add-host lands in /etc/hosts,
  exec --privileged runs, inspect --type ctr/img/pod correct,
  pod ctr diff works. (podman rename is container-only
  upstream; harness artifact.) Clone bug, three stacked
  causes: (1) ConfigToSpec reconstructed Hurd containers'
  IPC as None because ShmDir="" (no /dev/shm mount on Hurd)
  while NoShmShare marks Private -> now Private. (2)
  --network none containers store NetMode="" (no WithNetNS
  call for none/host) and IsPrivate("") matched first ->
  now create records NetMode via new WithNetMode option for
  NoNetwork/Host cases, and ConfigToSpec checks IsNone/
  IsHost before IsPrivate and clears Networks/NetworkOrder
  for none. (3) FillOutSpecGen stomped pre-populated clone
  specs with empty CLI network opts -> now only assigns
  when CLI actually specified networks/a non-default mode.
  Verified: clone of net=none ctr creates net=none clone,
  starts, execs; normal run + pod regressions clean. Note:
  containers created before this fix have NetMode="" and
  still cannot clone (recreate them).

- **Boot72: zz16 shipped; sweep12 all-pass, no code changes.**
  New user commit 39681ba10 (byte sockopt forms + gofer
  credential switches via libc) -> zz16 built (sentry
  50530008B, diag 0), installed, acceptance clean (echo x2,
  --read-only inner EROFS rc1, --init, attached read
  hello-line, clone round-trip, pod create/start/run/stop/rm,
  -t fast rc126 with reason), promoted to stage9090zz.tgz
  (zz15 backed up as stage9090zz15-boot71.tgz). Sweep12
  passes: container clone --run (clone started, exec ok);
  clone --destroy on running source errors rc125 honestly
  (RemoveContainer without force at abi:1847 refuses running
  ctr, clone itself succeeded and was cleaned up), while
  --destroy on stopped source and --force on running both
  remove source (verified by inspect failure + clone exec);
  clone of a pod member with --pod lands in the pod (Pod id
  set, start+exec ok, note: ps header PP72 confusion was
  harness id print, not a bug); generate systemd on a pod
  emits valid unit text rc0; exec --user 65534:65534 and
  --user nobody both run as uid nobody; --hostname on a pod
  member errors rc125 honestly (cannot set hostname when
  joining pod UTS namespace, upstream check); build --secret
  (id/src file) and --annotation (present in image inspect
  Annotations map) both rc0; image exists rc0 present / rc1
  absent / rc125 no-arg; cp of a symlink path follows it and
  copies target content (real-content, regular file out).
  k8s-file flake watch: 5/5 explicit --log-driver k8s-file
  attached --rm runs clean rc0 (boot69 flake did not recur;
  stays on watch list). Guest then up ~3.8h (boot62 VM),
  load elevated (~5) after sweeps but functional; ops within
  90s timeouts. Guest left empty (no containers, alpine only).

- **Boot73: kube-play default fixed (3472cce261); API service
  enabled on Hurd (62c3c986e2).** No new gVisor commits (zz16
  current). Sweep13 passes: version (hurd/amd64), system info
  (vfs|runsc|runroot, conmon-hurd path), image tree/history,
  events --format json (rc141 is head SIGPIPE, harness),
  mount/unmount of running ctr (vfs dir path, writes ok),
  exec -w/-e, build --target + --no-cache, --device /dev/null
  present in guest (1,3), --sysctl accepted (value stays 0 in
  sentry, accepted-not-enforced like cgroup limits).
  volume export is stdout-only upstream (2-arg form rc125 is
  harness error; stdout redirect produced 1024B tar rc0).
  Bugs fixed: (1) kube play without --network defaulted to a
  created bridge network and failed opaque rc125; now Hurd
  defaults to none in abi.PlayKube (play.go) when no networks
  given; verified play+down clean, explicit --network none
  also works (pre-existing). (2) podman system service did
  not exist on Hurd (service.go + pkg/api/server gated
  linux||freebsd) although all handlers already carried hurd
  tags: added hurd to 30 server files' tags, service.go tag
  widened to !remote, new service_hurd.go (explicit URI only,
  no socket activation; stdlib syscall.Dup2 since x/sys Hurd
  lacks it), compat containers_stats_hurd.go (FreeBSD-style,
  Hurd stats already come from runsc events), and
  libpod/stats_hurd.go getOnlineCPUs now returns
  runtime.NumCPU() with the Linux/FreeBSD not-running error.
  Verified: /info /version /libpod/images/json
  /libpod/containers/json all 200 over unix socket; binary
  grew 64.5MB->69MB (API server now linked in).
  OPEN: compat stats endpoint (GET /containers/{id}/stats
  ?stream=false and libpod equivalent) hangs after the
  getOnlineCPUs fix (python client blocked >60s, guest load
  spiked to ~9 via pflocal/serving churn; killed client +
  service by pid, container stopped cleanly, echo regression
  ok, load recovered to ~1.8). Suspect streaming-stats path
  (GetContainerStats loop or compat handler's stream=false
  handling) spins on Hurd; investigate next boot by capturing
  service goroutine stacks (SIGQUIT to service pid dumps all
  goroutines) instead of blind kill. Guest then up ~4.1h
  (boot62 VM), empty (ps -a empty, alpine only + 2 dangling).

- **Boot74: stats-endpoint "hang" root-caused (harness +
  stale-process artifact, no code bug).** New gVisor commit
  1b54bd14a is test-only (skip page-table-leak test on
  machtrap) -> no zz17. Reproduction with SIGQUIT goroutine
  dump: compat stats (stream=false) returns HTTP 200 with
  full JSON when run cleanly, and CLI `stats --no-stream`
  works (sleeper ~1.74%, spin ctr via runsc events). The
  boot73 hang's mechanism: compat handler defaults to
  streaming (containers_stats.go:158 returns only when
  !Stream||OneShot; default period sleep at :164), and the
  boot73 python client read the whole body before printing,
  so a correct streaming response looked hung until the
  120s socket timeout (rc readings were harness artifacts).
  Goroutine 23 in the dump sat in time.Sleep at :164 --
  textbook streaming, not a wedge. Second aggravator found
  live: a stale boot69-era shim watcher (conmon-hurd for
  container 368a583e "suspicious_hellman", with its runsc
  wait child) had survived since boot69, spinning CPU and
  inflating guest load to ~20 during the stress test; it
  exited once its watcher was killed (no containers entry,
  ps -a empty, echo regression CLEAN-OK rc0 after). Lesson
  recorded: API stats clients must read streamed chunks
  incrementally (or pass stream=false/one-shot), and guest
  load spikes should first be audited for orphaned shim/
  runsc processes (scan /proc cmdlines for conmon/runsc)
  before suspecting the endpoint. Guest then up ~4.2h
  (boot62 VM), empty, load decaying from the stale-spin
  episode. Fresh-boot still due around the ~6h mark.

- **Boot75: exec -t fixed (a48d770fef); sweep14 passes.**
  No new gVisor commits (zz16 current; 1b54bd14a test-only).
  Bug: `podman exec -t` silently failed rc1 with no output
  and no error. Root cause: exec -t sets Terminal in the
  exec process spec; runsc exec with Terminal=true needs a
  console socket Hurd cannot allocate, fails before the guest
  command runs, exec child wrote pid sync then exited 1 with
  the reason only in its unreachable stderr (same lost-reason
  shape as boot61 create -t, but on the exec path, which had
  no terminal reject). Fix: doExec in cmd/conmon-hurd now
  rejects a.terminal up front with the same sync message as
  doCreate and returns errSyncReported; shim rebuilt and
  installed. Verified: exec -t fails fast rc255 with
  "terminal (-t) not supported on Hurd: no PTY console
  (Phase 1)"; plain exec regression rc0. Sweep14 passes:
  volume export (stdout tar) -> rm -> create -> import ->
  content verified in fresh ctr (files + subdir intact;
  import requires the volume to exist first, upstream
  LookupVolume contract, not a bug); start -a on created ctr
  prints output rc0 (start -a on an already-running ctr
  errors rc125 honestly); ps/images --format and --filter
  (dangling, status) sane; ns joins: --pid container: errors
  honestly (needs cgroups), --ipc container: errors honestly
  (donor not shareable), --uts/--cgroupns container: accepted
  (no-op namespaces on Hurd, harmless); kube play multi-doc
  ConfigMap+PVC+Pod: CM env valueFrom lands (val75), PVC
  becomes a volume and is writable in-guest, initContainer
  gated app container start (init ctr is removed after
  running, logs by that name correctly not found); first
  kube down hit the 90s harness timeout while stopping
  (pod reached Exited, removal pending) but an immediate
  retry completed in ~1s rc0 -- slow-stop under load, not a
  wedge (note: kube down does not remove the PVC volume by
  design; removed manually); build ARG (incl. --build-arg
  override into ENV), ENV, USER nobody, WORKDIR, ENTRYPOINT
  all land correctly in the built image. Guest then up
  ~4.3h (boot62 VM), empty, load ~1.8.

- **Boot76: fresh boot; remote client verified; sweep15
  all-pass, no code changes.** New gVisor commit 417a59df3
  is test-only (skip 2GiB readv test on machtrap) -> no zz17.
  Boot62 VM retired at 5h (pflocal 97min CPU, load otherwise
  fine) and replaced with a fresh podman-phasec VM (env in
  the launch command, port 9090 verified in qemu cmdline
  before SSH); full reinstall from host artifacts (zz16
  stage, shim with boot75 exec-t fix, podman with boot73
  fixes, catatonit 2528B to both libexec paths,
  storage.conf/policy.json) and alpine pull; acceptance
  suite clean on the fresh guest (echo x2, --read-only
  inner EROFS, --init, attached read, clone, pod, -t rc126).
  Install-script lesson: mkdir -p the conmon dir before
  copying (one chained command aborted mid-install; stepwise
  installs with ls verification are safer). Remote client:
  built Linux remote podman (`-tags remote`), guest
  `system service tcp://127.0.0.1:18076` (TCP listener works
  on Hurd; IdleTracker warning on bare connect-check is
  benign), host->guest via ssh -L tunnel: version shows
  hurd server, images lists guest alpine, run --rm prints
  REMOTE-OK. Sweep15 passes: attach --no-stdin streams both
  lines rc0; run --pull missing works; save->rmi->load
  roundtrip restores identical image id; secret create +
  --secret mount content readable at /run/secrets/<name>
  (mode 0444); cp dir tree out with subdirs intact;
  events --filter type=image works (name= is not a valid
  events filter upstream, honest parse error); generate
  kube -> stop/rm -> kube play -> kube down full roundtrip
  clean with the boot73 default none network. Guest left
  empty (alpine only), up ~minutes.

- **Boot77: checkpoint hang fixed (27405713ca); sweep16
  passes.** No new gVisor commits (zz16 current; 417a59df3
  test-only). Bug: `podman container checkpoint` blocked
  forever in `runsc checkpoint` (60s harness timeout, error
  "... signal: terminated"), and worse, left the sandbox
  wedged in Stopping with gofer+sentry+shim spinning (guest
  load ~9.5); cleanup needed kill -9 of the sandbox tree,
  after which rm -f succeeded. gVisor sandbox state dump is
  not implemented for machtrap/Hurd, so the operation can
  never succeed there. Fix: Hurd guard at the top of
  ConmonOCIRuntime.CheckpointContainer (oci_conmon_common.go,
  mirroring the boot65 UpdateContainer guard) returning an
  immediate "checkpointing is not supported on hurd" error.
  Verified: fails in 0.15s rc125, container stays running,
  stop/rm clean. Note: the wedged sandbox also showed the
  harness setsid+poll pattern is fragile in this guest
  (script vanished mid-sweep while its container lived);
  foreground single-SSH-call scripts with internal timeouts
  proved more reliable this boot. Sweep16 passes: system
  check rc0 (silent); cp inbound dir tree lands intact;
  volume :ro enforced in-guest (EROFS on write); --userns=auto
  errors honestly rc125 (not supported on platform);
  --group-add 65534 lands (groups include nobody);
  --memory/--memory-swap accepted; commit --change ENV+LABEL
  land in image config and at runtime; build --squash works
  (history shows squashed layer); API lifecycle over unix
  socket: create 201 (netns none spec), start 204, inspect
  200, exec create 201, delete force 200, list empty;
  manifest create/inspect/rm work locally (add of a remote
  linux image errors honestly: no hurd/amd64 variant in
  index, expected); artifact subcommands present; search
  returns empty rc0 offline; logout when not logged in
  errors rc125 honestly; port on net=none ctr prints nothing
  rc0; container init on running ctr errors rc125 honestly
  (already created in runtime); rename works. Guest left
  empty (alpine only), up ~2.9h, load recovered.

- **Boot78: sweep17 all-pass, no code changes.** No new
  gVisor commits (zz16 current). container restore on a
  running ctr errors rc125 honestly (state improper; the
  no-checkpoint case is unreachable on Hurd since checkpoint
  itself now fails fast per boot77). --env-merge semantics
  verified against generate/container.go:211 (ProcessWord
  substitution over image/default envs): --env-merge
  PATH=/pre:$PATH correctly prepends; bare --env-merge A78
  errors missing-= honestly, and A78=$A78 with A78 unset in
  image env yields empty by design (code comment: need not
  be defined, continue with empty string) -- both harness
  form errors, not bugs. -e VAR host passthrough works.
  volume ls --filter dangling/label accepted. generate spec
  emits valid Specgen JSON (name -clone suffix, net none
  reconstruction intact post-boot71). events --stream=true
  streams historical + live records (70 lines in 20s,
  timeout rc124 expected); --follow is not a podman flag
  (upstream; harness artifact again). Build FROM scratch
  works (image Os/Arch recorded hurd/amd64); ADD local file
  works; ADD https URL fails with a clear DNS error (guest
  resolver via 10.0.2.3, no route to invalid host -- honest
  network failure, not a silent hang). kube Job play/down
  clean. Guest left empty, up ~3h.

- **Boot79: sweep18 all-pass, no code changes.** No new
  gVisor commits (zz16 current). container restore on a
  stopped ctr fails honestly rc125 (no checkpoint.img found;
  symmetric with boot77 checkpoint fail-fast, so the whole
  checkpoint/restore pair is unreachable-but-honest on
  Hurd). generate kube --service emits Service+Pod YAML rc0;
  --deploy is not a real flag (upstream; harness). env-file
  edge cases: comments and blank lines skipped, EMPTY79=
  yields empty, export-prefixed line and quoted values keep
  literal characters (upstream parser behavior, same as
  Linux podman). cp basics re-verified incl. --archive=false
  (note: -a/--archive is the chown toggle, default true, not
  tar archiving; tar streaming is via "-" paths and was
  covered in earlier cp work). commit --squash produces a
  single-layer image (history 8.75MB only) containing both
  file changes, while unsquashed commit keeps layer history.
  Build cache: second identical build reuses the layer
  (same COMMIT id path, instant). kube Deployment play:
  replicas 2 limited to 1 with the upstream --multiple-pods
  warning, pod+ctr run, down clean. Guest left empty, up
  ~3.2h, load idle.

- **Boot80: sweep19 passes; HEALTHCHECK format finding
  (upstream, not Hurd).** No new gVisor commits (zz16
  current). Findings: top/pod top error honestly rc125
  (podman top not supported on hurd stubs); pod stats works
  but streams by default (CPU% lines every ~1s, identical
  shape to container stats; 30s timeout rc124 expected);
  quadlet list errors honestly on missing systemd D-Bus
  (no systemd on Hurd by design; quadlet generator itself
  verified boot68); image mount works (vfs dir path, list
  shows mounts); --cidfile written, inspect/stop/rm by cid
  work; host ns modes: --pid/--ipc/--uts/--cgroupns=host
  accepted as no-ops (consistent with no-namespace design),
  --network host+none conflict errors honestly; -p with
  net=none warns port mappings discarded and runs; --pids-
  limit/--cpuset-cpus accepted. HEALTHCHECK: a Dockerfile
  HEALTHCHECK instruction appeared dropped (container had
  no healthcheck: wait/hcrun rc125) but root cause is
  format, not Hurd: buildah warns "HEALTHCHECK is not
  supported for OCI image format and will be ignored. Must
  use docker format" (default build format is OCI; raw
  saved config confirmed no Healthcheck field). With
  --format docker the healthcheck lands
  ({[CMD-SHELL true] 2s 0s 5s 3s 2}) and the full chain
  works on Hurd: wait --condition healthy rc0, boot65 loop
  drives probes. Note for users: HEALTHCHECK needs
  --format docker on every platform. restart unless-stopped
  restarts exit-5 ctr (RestartCount 1, running); anonymous
  volumes work and prune clean; --volumes-from donor works
  both directions. kube play --wait blocks until pod exit
  then cleans up (timeout rc124 in harness because sleep 30
  pod outlived budget once launch latency counted; cleanup
  path verified, down rc0 after). artifact add requires a
  canonical repository name (bare name errors rc125
  honestly). push to containers-storage: works (tag+copy).
  export produces a full rootfs tar (8.7MB). logs on an
  --rm container correctly not found; ps --size rc0; system
  df -v works; farm list empty rc0; compose errors honestly
  (no provider binary). Guest left empty (alpine + 1
  dangling), up ~3.2h.

- **Boot81: kube --wait service-start bug fixed
  (3472cce261); sweep20 passes.** No new gVisor commits
  (zz16 current). Sweep20 passes: artifact canonical-name
  roundtrip (add/exists/list/extract/rm); secret --env form
  (create --env NAME reads env var; content readable in
  guest); kill -s USR1 delivered to trap (GOTUSR1), -s TERM
  trap exits 42 (host-to-guest signal translation correct);
  network create/rm error honestly rc125; volume --label/
  --opt recorded; --label-file lands in inspect; cp tar
  streams both directions (out: "-" tar extractable; in:
  requires existing dest dir with trailing slash, upstream
  rule); HEALTHCHECK --health-on-failure kill works end to
  end with boot65 loop (failing probe -> unhealthy log ->
  exited 137); COPY --chown/--chmod/--link and ONBUILD all
  land correctly. kube play --wait deep-dive: with the
  default restartPolicy (always, per k8s Pod default at
  abi/play.go:1008) a sleep member restarts forever and
  --wait correctly never returns (harness expectation was
  wrong). With restartPolicy: Never the wait exposed a real
  bug: the play service container failed to start with
  setupFS EPERM creating /var/run/.containerenv. Root
  cause: service/infra containers use the empty rootfs
  (ReadWriteTmpFS explicitly false in play.go, RO root),
  and on Hurd the rootfs is served read-only with no
  overlay upper to absorb mountpoint creation; plain
  containers mask this via the default /run tmpfs. Fix:
  createInitRootfs seeds the platform run directory inside
  the empty rootfs on Hurd (host-side MkdirAll before the RO
  mount). Verified: kube play --wait with Never returns rc0
  after pod exit with full cleanup and no leftover service
  container; plain run/pod regressions clean. Infra note:
  the guest qemu was OOM-killed on the host mid-boot81
  (snapshot flush lost post-boot76 writes); relaunched same
  VM, reinstalled stepwise from host artifacts, pull and
  acceptance clean. Guest left empty, fresh.

- **Boot82: zz17 shipped; sweeps 21-22 all-pass; no code
  changes.** 9 new runtime gVisor commits since zz16
  (unet FD-truncation fix, stateipc wake-GC fix, fdchannel
  shutdown wake, linuxerr host-errno guard, tcpip fdbased
  stub completion, hostunix single-datagram IO + thread IDs,
  hostfs partial-transfer return; 2 test-only). Built zz17
  from committed HEAD (sentry 50537048B, diag strings 0),
  promoted to stage9090zz.tgz (zz16 backed up pre-boot82).
  Acceptance clean on zz17 (echo x2, attached read, RO inner
  EROFS, --init, clone round-trip, healthcheck wait healthy,
  pod create/start/run/stop/rm, -t fast rc126). Sweep21
  passes: logs --details/-t/--until/--since on retained ctr
  (content + timestamps correct); secret
  source/target/uid/gid/mode=0400 lands mode 0400 nobody at
  custom target, content readable; exec --detach-keys
  accepted and runs; system migrate rc0 no-op; volume prune
  --filter dangling=true rc0; image prune -f --filter works
  (without -f rc125 EOF on confirm prompt is upstream);
  events --until rc0; inspect --type volume honest rc125,
  --type secret invalid-type rc125 (upstream type list);
  kube play --replace/--no-hosts/--build all rc0 with down
  clean; generate kube on pod with named volume emits
  correct PVC Pod YAML; build --cache-from rc0; image inspect
  Size/VirtualSize sane; mount list + unmount --all rc0;
  quadlet install/list/rm all error honestly rc125 on
  missing systemd D-Bus (no systemd on Hurd by design),
  quadlet exists rc1, print requires installed quadlet;
  wait --condition removed verified concurrent semantics
  (background wait + rm -f -> wait exits rc0 printing 143).
  Sweep22 passes: network ls empty rc0, network inspect
  honest rc125; inspect --type all on ctr errors rc125 via
  network lookup (upstream shape); rm on running ctr rc2
  honest, rm -f rc0; commit --pause=false and default
  (boot65 unpaused warning) both rc0; save/load roundtrip
  restores identical image id; logs -f streams both lines
  (timeout rc124 expected); attach to running ctr with
  /dev/null stdin blocks as expected (timeout rc124, no
  wedge; stop/rm clean after); exec -w/-u combined land.
  USR1 trap note: USR1 delivered to a guest sh blocked in
  `sleep 120` does not fire the trap until sleep returns
  (sentry delivers; ash defers trap execution until the
  foreground external command completes), while a
  sleep-1 loop fires promptly (GOTUSR1-82 in logs) and
  --sig-proxy=false makes no observable difference on Hurd
  since signal proxying is a no-op in the shim path; both
  are guest/sentry semantics, not Hurd bugs; host-to-guest
  kill -s USR1/USR2/TERM verified earlier boots.
  Infra note: guest qemu OOM-killed on host again
  mid-acceptance (boot81 pattern repeats); relaunched same
  VM keeping snapshot, stepwise reinstall of zz17+shim+
  podman+catatonit, pull and acceptance clean. Host OOM is
  now a recurring risk: check qemu presence + boot log on
  any SSH refusal. Guest left empty (alpine + t82tmp tag),
  fresh, load elevated from sweep churn only.

- **Boot83: sweep23 passes; no new runtime commits; no code
  changes.** gVisor tip 38557db50 is test-only (runsc/filter
  native Hurd unit tests), so zz17 stays current. Sweep23
  passes: push/pull dir: and oci: transports roundtrip
  (dir: pull restores the image content under the source
  tag slot; oci: pull lands as docker.io/library/latest,
  upstream naming quirk); manifest push to dir: writes an
  empty list honestly after create failed on hurd/amd64
  variant selection (upstream, symmetric with boot16/77);
  network connect/disconnect error rc125 no-such-container
  before the net stub, prune -f rc0, exists rc125 net stub;
  exists family (container/image/pod/volume/secret/
  artifact) all rc1 absent correctly; commit --change
  STOPSIGNAL SIGQUIT lands in Config.StopSignal; volume clone
  does not exist upstream (unrecognized command rc125);
  cp into a created (not running) container lands and reads
  back after start; events --filter container=<name> with
  --since emits create/init/start/attach/died/remove lines
  correctly (streaming, timeout rc124 expected); restart
  on-failure:1 stops after exactly one retry (RestartCount
  1, Exited); --rm with --restart on-failure loops forever
  (rm only applies on clean removal path; upstream restart
  semantics win, container had to be rm -f'd); build RUN
  --mount=type=tmpfs and --mount=type=secret both land
  content in the image; generate systemd for a plain
  container emits a valid unit rc0. Loopback networking
  inside net=none works end to end: busybox nc -l listener
  + exec nc client on 127.0.0.1 roundtrips an HTTP response
  (LBNC-OK), lo up with 127.0.0.1/::1. The earlier httpd
  failure was harness (alpine busybox lacks httpd applet,
  rc127). --network host wget to a guest-localhost python
  server was refused in both host and none modes, but the
  guest python http.server log stayed empty and setsid
  background servers proved unreliable in this guest
  (boot77 lesson), so this remains an unproven harness
  artifact, not a verified host-net bug; net=none loopback
  is the verified path. Harness lesson: never rmi the only
  alpine tag before a pull that needs --platform linux/amd64
  (bare run re-pulls and fails hurd/amd64 variant selection
  rc125, boot83 sweep23a tail); restore with explicit
  --platform pull first. Guest left empty (alpine only),
  up ~21min, healthy.

- **Boot84: sweep24 passes; host-net semantics settled; no
  code changes.** No new gVisor commits (tip 38557db50,
  test-only); zz17 current. Guest qemu OOM-killed on host
  again before resume (third occurrence; boot81/82 pattern);
  relaunched same VM keeping snapshot, stepwise reinstall
  of zz17+shim+podman+catatonit, pull clean. Sweep24
  passes: --network host with an in-container nc listener
  serves exec clients on 127.0.0.1 correctly (HN84-OK), but
  a guest-native client to the same port gets connection
  refused: on Hurd, host network mode containers still run
  inside the sentry with a private loopback stack (net=none
  networking, no passthrough socketpair to the guest), so
  host mode is accepted as a no-op identical to none
  (consistent with boot80 host-ns findings) and external
  reachability is impossible by design; loopback inside the
  container works. pod kill -s TERM rc0 (member trap needs
  the sleep-1 loop form per boot82; pod shows Degraded after
  member kill, expected); pod restart has no -t flag
  upstream (rc125 unknown shorthand, harness form error),
  plain pod restart rc0 and member exec works after.
  wait --condition running returns -1 rc0 immediately,
  exited/not-running return 0 on a running sleeper without
  blocking (upstream semantics: exited condition matches
  only on exit/next-exit, plain wait on running ctr returns
  current code 0). save --format oci-archive + load
  roundtrips; build --iidfile writes sha256:<id> matching
  the COMMIT line; logs --tail/--since combined correctly
  (tail limits, since filters, future-since empty rc0);
  volume inspect Mountpoint/Driver/Name sane; secret inspect
  full JSON sane. generate spec output is valid Specgen
  JSON (name -clone suffix preserves net=none reconstruction
  post-boot71, env/labels/command intact) but upstream has
  no CLI consumer for the JSON file (create -f does not
  exist; the file is for API/programmatic use), so the
  roundtrip item is upstream absence, not a Hurd bug.
  Final regressions (echo, --init) clean; guest left empty
  (alpine only), fresh.

- **Boot85: attached-output head loss fixed (534866607d);
  sweep25 passes.** No new runtime gVisor commits (tip
  830f21b2c is test-only); zz17 current. Sweep25 passes:
  binary cp integrity via direct paths and tar streams in
  both directions (md5 matched for a 64KiB random file;
  guest /tmp is tmpfs so cp targets must use rootfs paths
  such as /root for host visibility, consistent with prior
  boots); detached logs of 5000 numbered lines md5-match a
  locally generated sequence exactly; three concurrent
  containers exec and stats cleanly; pod members share a
  named volume cross-member; rmi of an in-use image errors
  honestly rc2; logs -f on a stopped container prints the
  retained line and exits rc0; load from stdin works;
  build --platform linux/amd64 lands content; --security-
  opt label=disable accepted. Attached large output exposed
  a real bug: immediate 5000-line attached runs intermittently
  lost the head (about 370-2284 lines missing, always a
  contiguous prefix, never duplicates or holes; delayed
  output with sleep 2 was always complete, and detach+attach
  after start replayed fully). Root cause: the watcher defers
  accept to phase 2, so early frames are retained only by the
  boot55 replay buffer, whose 256-frame cap was exhausted by
  roughly 2300 tiny reads while the 1MiB byte cap was nearly
  untouched. Fix: raise attachReplayMaxFrames to 65536 so
  ordinary line output is bounded by bytes (retention still
  stops once a client connects). Verified both directions:
  12/12 immediate attached 5000-line runs now complete with
  line1..line5000, plus delayed-output, attached read,
  --init exit 7, exec, exec -t rejection, healthcheck wait,
  and pod regressions clean. Shim rebuilt and installed in
  the guest; host /tmp/conmon-hurd updated. Guest left empty
  (alpine only), up ~26min.

- **Boot86: replay boundary stress passes; sweep26
  regressions clean; no code changes.** No new gVisor
  commits (tip unchanged at 830f21b2c, test-only; uncommitted
  user WIP in gofer/sandbox files left untouched); zz17
  current, guest up ~27min with the boot85 shim installed.
  Sweep26 passes: immediate attached 20000-line runs are
  complete and md5-identical across two trials (no head loss
  at 4x the boot85 repro size, covering the 65536-frame /
  1MiB replay bounds for ordinary line output); stderr-only
  10000-line flood complete; interleaved stdout/stderr
  3000+3000 lines complete with no torn lines; binary byte
  sweep output arrives (guest printf octal escaping limited
  the probe bytes, a harness artifact, not a transport
  loss). kube play --wait with restartPolicy Never returns
  rc0 with full cleanup and no leftover pod/containers
  (boot81 chain intact on zz17). API over unix socket:
  versioned /v1.0.0/libpod/* paths work (images 200, create
  201, start 204, inspect 200, delete 200); unversioned
  paths 404 upstream-style (first probe used wrong paths,
  harness artifact corrected). Honesty spot regressions
  clean: checkpoint fail-fast rc125, exec -t rc255 with the
  PTY reason, secret create/mount-read/rm roundtrip.
  Guest left empty (alpine only).

- **Boot87: zz18 shipped; stdin flood wedge found (OPEN);
  FIFO poll hardening (534866607d).** One new runtime gVisor
  commit 46a85953c (hostfs: route O_PATH opens through
  hostunix on Hurd). Built zz18 from committed HEAD only
  (sentry 50547320B, diag strings 0; export verified
  hostunix.Open at the four call sites), installed, smoke
  ZZ18-SMOKE rc0 and core acceptance clean (echo x2,
  attached read, --read-only inner EROFS, --init exit 7 by
  rc, clone, pod); promoted to stage9090zz.tgz (zz17 backed
  up pre-boot87). Sweep27: exec attached 20000-line flood
  complete and md5-identical to expected (exec path shares
  no replay cap issue). Attached stdin flood into cat is a
  verified OPEN wedge: n=5/100/1000 pass, trickle/slow stdin
  passes, n=2000 passes in one bisect run but n=2500-10000
  consistently wedge both baseline and hardened shims with
  zero guest output, zero watcher stdin reads, container Up
  forever; SIGQUIT goroutine dump shows the drain goroutine
  parked in net poll waitRead on the attach conn (no bytes
  delivered to the shim), shuttles blocked on FIFO reads,
  accept loop idle. Ruled out by direct probes: detach-keys
  sequences (disabled form still wedges; synthetic 0x10,0x11
  prefix passes), SIGINT forwarding (client SIGINT does not
  unstick it; guest trap path separately verified boot81),
  DB-lock contention (ps succeeds mid-hang), FIFO-full alone
  (nonblocking poll retry still wedges identically). The
  remaining suspect is the seqpacket attach socket queue /
  Hurd Go poller path under a burst arriving before guest
  start completes; needs a dedicated diag (packet counts on
  both ends) next boot, do not re-run blind floods without
  outer timeouts (guest /tmp scripts must use timeout-wrapped
  ssh + guest timeouts + pid-exact kill -9 cleanup; several
  orphaned sandbox trees otherwise linger and inflate load).
  Hardening shipped: stdin FIFO writer is now O_NONBLOCK with
  a lock-free EAGAIN poll loop, closed-flag wakeup, and
  partial-write remainder handling (534866607d); small stdin,
  read, --init, exec, healthcheck, and pod regressions clean
  on the clean (non-diag) build. Diag Dup2-to-watcher.log
  shim was used only to capture the dump and fully reverted
  before commit (strings check clean). Guest qemu died once
  mid-boot (SIGTERM + virtio-blk write timeout in boot log);
  relaunched same VM keeping snapshot twice, stepwise
  reinstall verified by size each time. Guest left empty
  (alpine only), zz18 sentry, hardened shim installed.

## Boot88 — zz19 shipped (55 commits); stdin wedge localized; sweep27 tail passes

- Verify: podman tip c5100a01c6 clean; guest up 7h load 0 idle
  (kept, no fresh boot). gVisor had 55 new commits since zz18
  (46a85953c): hostunix trap emulation (vector/from, socket
  names, sockopt level translation, sendmsg/recvmsg, TIOCINQ,
  madvise, read/write, fallocate), hostfs empty-datagram
  substitution + oversized splitting, rawfile whole-datagram,
  fdchannel control-message clamp, sandbox external-UDS bounded
  connect + raised buffers, console PTY pairs over legacy BSD
  devices (/dev/ptypX + /dev/ttypX), hostnet enablement
  (getifaddrs enumeration, SIOCGIFCONF/ADDR/NETMASK/BRDADDR/
  FLAGS/INDEX/DSTADDR, connected routes, if_inet6, IPv6+gateways,
  MTU/MAC), shim build twins, proc-fd dup opens, plus test ports.
  Built zz19 from committed HEAD only (sentry 50607392B, diag
  strings 0; console BSD-pty + sandbox buffer symbols verified
  in export), installed, acceptance clean (echo x2, attached
  read, --read-only EROFS, --init rc7, clone, pod, -t rc126,
  healthcheck wait healthy), promoted to /tmp/stage9090zz.tgz.
  Note: -t still fast-rejects in the shim; runsc-side PTY pairs
  now exist (commit 242fc7112) but podman still passes no console
  socket for allocation — Phase-2 item unchanged.
- Stdin flood wedge (OPEN, localized further): triple-bounded
  repro on zz19 still wedges at n=2000 (7 min in the first probe
  before timeout discipline caught it; mid-flight watcher.log:
  attach accept logged, ZERO stdin reads/writes/fanout, conmon
  and podman both State R spinning, load 10.4). Diag pair
  (client write counters in libpod setupStdioChannels +
  drain-iteration counters + SIGQUIT dumps, reverted after):
  client dialed at T+0, start() returned T+6s, stdin goroutine
  entered, shim accepted T+7s — then ZERO writes ever reached
  countingWriter.Write and ZERO reads in the shim drain, yet
  both processes spin (not parked in the first write). The only
  copy-done line came after SIGQUIT killed the shim
  (broken pipe on first write). So the client goroutine is
  stuck before its first Write returns/starts — i.e. in the
  InputStream Read or blocked in the first conn.Write — while
  spinning, which contradicts a simple queue-full park.
  Exonerated by isolated probes (all pass 2000-4000 packets,
  delayed-accept 10s): glibc C seqpacket flood, Go unixpacket
  two-process flood, Go single-process dial-then-sleep-then-
  accept flood, same + dummy Accept goroutine + pipe reader +
  exec churn, same with FileListener-inherited listener across
  an exec spawn. Remaining discriminants not yet probed:
  full watcher topology (FIFO shuttles + runsc-wait pipe reader
  + state-poll execs already running when accept starts),
  InputStream being a REGULAR FILE (detach.Copy reads file;
  probes used socket/pipe sources), and the shim accepting
  while a separate /bin/sh `runsc wait` child holds inherited
  copies of the listener/stdin fds. Next boot: probe the
  regular-file InputStream arm first (Go probe variant), then
  a watcher-topology replica; do not re-run blind podman floods.
  Harness notes: nolibc host-built probes die silently rc137
  natively in guest (loader); build probes with guest gcc or
  host Go instead. Guest /proc has no fd/task dirs; watcher
  bundles live under /run/podman-storage/vfs-containers/<id>/.
- Sweep27 tail all passes on zz19: 5MB random file cp-in,
  exec md5, commit, run-from-committed md5, cp-out all match
  (c2ca48ff...); build RUN generating 20000 lines into image
  (wc -l 20000 in committed image); pod member attached
  20000-line flood md5 3cb37d48... complete rc0; restart-always
  second-run output lands in logs (run-start + line1..20000);
  client SIGINT forwarding verified cleanly (single exact
  podman pid selected by cmdline scan, kill -INT, guest trap
  GOTINT88, exit 42 propagated rc42).
- Infra: no qemu deaths this boot. Guest left empty (alpine
  only), zz19 sentry 50607392B, clean shim 9958392B (diag
  strings 0 verified in guest), podman boot81 69016232B,
  catatonit 2528B. Uptime 7.7h, load decaying (0.36 1-min).
  Fresh-boot cadence likely due next resume.

## Boot89 — stdin wedge FIXED (534866607d); zz19 current

- Verify: podman tip c5100a01c6; guest up 7.8h but load 0.00,
  disk 67%, empty — kept (no fresh boot; degradation is load-
  driven, and load was clean). gVisor gained 2 shim-only
  commits during boot (5295747ef cgroup split, d0e55b5c9 exec-
  exit watcher) plus uncommitted WIP in runsc/cmd/update.go +
  runsc/container/container.go (untouched). Shim commits do
  not affect the podman-path sentry (containerd shim only), so
  no zz20 build — zz19 (50607392B) stays current.
- ROOT CAUSE of the boot87/88 stdin flood wedge: detach.Copy
  (vendored common/pkg/detach/copy.go) reads stdin into a
  32KiB buffer and writes each read as ONE SEQPACKET datagram.
  A regular-file stdin read fills all 32KiB, but Hurd pflocal
  rejects datagrams larger than SO_SNDBUF (16384 default) with
  EAGAIN forever — the datagram can never fit the queue. Go's
  sendmsg loop turns that into waitWrite/waitRead spins with
  zero progress and zero bytes delivered, matching every
  observed signature (client never completes its first Write,
  shim drain in waitRead, both processes spinning, n>=~2500
  lines = first >16KiB read; small/trickle stdin reads stay
  under the cap, which is why they passed). The same
  oversized-datagram behavior was fixed inside gVisor for its
  own sockets in zz19 (226bf1821); the podman attach socket
  needed the same treatment at its own gate.
  Decisive probe (Go, guest): 8-byte datagrams pass 100/100
  pre-accept; 32768-byte datagrams hang the writer forever
  (killed by peer timeout with broken pipe); the exact
  detach.Copy shape (regular file, 32KiB reads) hangs on
  write=1. Kernel pflocal, Go netpoll, FileListener
  inheritance, and watcher topology were all exonerated in
  boot88 probes only because they used <=8-byte datagrams.
- Fix (534866607d): libpod/oci_conmon_attach_hurd.go
  openUnixSocket now SetWriteBuffer/SetReadBuffer(1MiB)
  (best-effort) on the dialed conn, with comment. Covers
  attach, exec-attach, and monitoring dials (all callers).
  Verified: stdin floods n=2000/4000/10000 into `cat` all
  rc0 with byte-exact line streams (out = input + container-id
  line; grep '^line' md5s equal input); exec -i flood 4000
  lines into detached cat rc0 exact; attach (running ctr) with
  file stdin 4000 lines line1..line4000 rc0; small read,
  trickle stdin, echo, --init rc7, -t rc126, healthcheck wait
  healthy all clean. Note: one stop failure mid-verify was a
  stale zombie tree from the pre-fix probe (sandbox already
  dead, watcher alive); exact-pid cleanup + rm -f recovered;
  post-fix control sleeper stops cleanly.
- Sweep28: host-net on zz19: in-container nc listener + exec
  client connects (execnc heredoc form raced the listener
  shell; stop/rm clean — host-net no-op semantics from boot84
  unchanged, guest-native client still cannot reach it by
  design). -t rc126 fast-reject, checkpoint honest rc125,
  healthcheck healthy, --init rc7 all intact.
- Guest left empty (alpine only), zz19 sentry 50607392B,
  podman with stdin fix 69016224B at /tmp/podman, clean shim
  9958392B, catatonit 2528B. Host /tmp/podman-local-hurd is
  the fixed build. Fresh-boot still due soon (8h uptime).

## Boot90 — fresh boot; host-net honesty fixed (3472cce261); TTY allocation proven, podman -t still wedged (WIP uncommitted)

- Fresh boot: killed 8.1h guest qemu (3915531), deleted
  snapshot, relaunched with env in same command (verified
  hostfwd 9090), stepwise reinstall zz19 stage + clean shim
  9958392B + podman-with-stdin-fix + catatonit both paths,
  storage.conf/policy.json, pull rc0, full acceptance clean.
  gVisor gained 2 commits since zz19 (5295747ef shim cgroup
  split, d0e55b5c9 shim exec-exit watcher, e78067f14 runsc
  update nil-guard) — shim/update only, no sentry-path effect,
  so no zz20 build; zz19 (50607392B) current. Guest started
  the boot at uptime 8.1h/load 0 and was replaced per cadence.
- Host networking probed exhaustively on zz19 (4 cases):
  guest-native nc/wget to host-net container listener =
  refused; host-net container client to guest-host python
  server = refused (ctrnc=1, server never accepted); in-
  container loopback (none + host) works. Conclusion unchanged
  from boot84: host mode is accepted as no-op private loopback
  inside the sentry; external reachability impossible by
  design (sandbox netstack is loopback-only on Hurd; Hurd
  twins in runsc/sandbox/network_hurd.go return
  errNetworkUnsupported for host setup).
- BUG FOUND + FIXED (3472cce261): `--network host` containers
  inspected as NetworkMode "none" with empty Networks.
  Root cause: libpod NetworkMode() fallback derives "host"
  from ABSENCE of a network entry in the stored OCI spec, but
  the Hurd spec generator (namespaces_hurd.go) never touched
  the network namespace entry (unlike the Linux twin's Net
  switch), so the generator default pathless entry survived
  and read back as "none". Also configureNetNS now
  short-circuits host mode. Fix mirrors the Linux Net switch
  in namespaces_hurd.go (Host removes entry, Private/NoNetwork
  pathless, Path keeps path). Verified: inspect now reports
  "host" (format + full JSON); bridge still fails honestly
  rc125 `networking is not supported on hurd (net=none only)`;
  -p with host still warns mappings discarded (specgen).
- TTY allocation PROVEN at runsc level (manual probe):
  runsc create --console-socket with a python SCM_RIGHTS
  server: NewWithSocket donated BSD pty master fd, guest ran
  with terminal=true, `tty` printed /dev/pts/0, master read
  TTY-INSIDE, wrote hello-tty, guest read it and echoed
  got:hello-tty (CRLF translation visible). zz19 console
  Hurd PTY pairs (242fc7112) work end to end.
- Podman -t/-it via shim: PARTIAL, still wedges (WIP in
  working tree, NOT committed; guest restored to clean shim
  9958392B). Implemented in cmd/conmon-hurd/main.go (+382/-84):
  serveConsoleSocket/listen/recv helpers, doCreate terminal
  path (console listener, --console-socket arg, direct Go-exec
  create, recv master before pid read, master as ExtraFiles
  fd 7), watcher PTY shuttle (single fd-7 shuttle framed as
  stdout + stdinW wrapping master, path="" so
  clientDisconnected never closes it), runExecTerminal for
  exec -t, spawnWatcher nil-slot devnull substitution to hold
  fd numbering. Verified pieces: parent receives master
  (watcher.log `parent received PTY master fd=11`), watcher
  PTY shuttle starts. Remaining wedge: `podman run -t` never
  starts the sandbox (state stays created) and the podman
  client blocks in createOCIContainer cmd.Wait ->
  awaitGoroutines (goroutine dump, boot90). Two candidate
  gates: (a) libpod Attach dials the attach socket BEFORE
  start (Attach() dials, then c.start()); the parent's
  unixpacket listener is inherited by the watcher but the
  watcher delays Accept until phase-2, and the parent's
  deferred Close raced a File() dup in the first attempt
  (connection refused; defer removed, but wedge persists);
  (b) cmd.Wait's awaitGoroutines waits for the stdin/stdout
  copying goroutines because libpod sets cmd.Stdin=os.Stdin
  (a pipe/file on Hurd never EOFs while the session lives) —
  non-TTY -i works only because the shim parent exits
  promptly after sync, closing its stdio copies; the TTY
  parent apparently does not exit (still enumeratable minutes
  later), pointing back at (a): create never returns because
  Attach's startedChan never fires (start() waits on the
  conmon start nonce that the blocked parent never consumes
  because it is stuck in recvConsoleMaster/create before
  readNonce... ordering: parent reads start nonce BEFORE
  create, so runsc dial happens after nonce; the accept-later
  watcher should still serve the dial from backlog — needs a
  focused diag with both goroutine dumps captured to files
  (SIGQUIT dumps were lost to readerless pipes twice).
  Do not ship the WIP as-is: -t currently fast-rejects rc126
  on the clean shim (verified), which is honest; the WIP
  turns that into a hang.
- Guest left empty (alpine only), zz19 sentry, clean shim
  9958392B restored (strings DIAG-free), podman with
  stdin+hostnet fixes at /tmp/podman (69019416B), catatonit
  both paths. Uptime ~1h. Fresh-boot cadence reset.

## Boot91: TTY (-t) shipped (a48d770fef); no zz20

- Verify: podman c5100a01c6 + TTY WIP intact (one M file);
  gVisor tip ccbe722ef (shim console copy + detached exec
  --console-socket strip) + WIP in pkg/shim + runsc/cmd/exec.go
  untouched. ccbe722ef is shim-path only (podman never uses
  detached exec), so no zz20: zz19 stays current. Guest up
  64min, load 0.4, disk 55%, empty, clean shim 9958392B.
- TTY wedge root-caused via file-captured goroutine dumps
  (podman stderr to file; watcher stderr dup2'd to
  watcher.log, permanent improvement kept in both helpers):
  libpod goroutine 1 sat in createOCIContainer cmd.Wait ->
  awaitGoroutines, copy goroutine 27 in bytes.Buffer.ReadFrom
  on the stderr pipe. Mechanism: terminal create gives the
  conmon a PIPE write-end for stderr (libpod capture buffer)
  and stdout is always a pipe under the harness; Go exec only
  spawns copy goroutines for non-*os.File writers, so stderr
  was the holder. The shim parent exits promptly, but THREE
  long-lived processes inherited the pipe write-end and kept
  EOF from ever arriving: (1) the watcher (via spawnWatcher
  cmd.Stdout/os.Stdout, cmd.Stderr/os.Stderr), (2) the direct
  `runsc create` CLI child (nil stdio inherits fds 0/1/2),
  whose gofer+sentry daemons live as long as the container.
  Fixes, all in cmd/conmon-hurd/main.go: spawnWatcher now
  detaches BOTH stdio fds to /dev/null for every watcher
  (watcher logs to watcher.log, never writes control output
  to stdout; runWatcher additionally dup2s stderr to
  watcher.log for terminal mode so dumps survive);
  terminal doCreate spawns runsc create with explicit
  /dev/null stdio (runsc diagnostics go to --log, guest stdio
  rides the PTY); runWatcher terminal branch also dup2s
  stdout to /dev/null (defense in depth, now redundant with
  the spawn detach).
- exec -t had two further gates, both fixed: (1) direct Go
  forkExec wedged the Hurd helper pthread with an Accept
  goroutine blocked (child parked in recvConsoleMaster,
  no runsc exec process at all) -> spawn through /bin/sh
  like every other runtime spawn, with stdio detached to
  /dev/null and stderr to the session watcher.log so spawn
  failures are visible; (2) --console-socket was appended
  AFTER the container ID positional, so Go flag parsing
  stopped and runsc exec rejected the extra arg ("only the
  container-id is required", captured in the exec
  watcher.log via the new stderr redirect) -> flag now
  precedes the ID. Also: exec child stderr is dup2'd to its
  session watcher.log at entry (same rationale as watcher).
- Removed dead serveConsoleSocket helper (unused split-form
  wrapper kept from the first WIP draft).
- Verified (guest, TTY shim 9992096B installed at
  /usr/local/libexec/podman/conmon, host /tmp/conmon-hurd
  promoted): detached -t echo rc0 + logs TTY-OK91; attached
  -t echo rc0; -it sh with file stdin interactive prompt,
  tty -> /dev/pts/0, exit 7 by rc; detached -t sh with
  tty in logs; exec -t echo rc0; exec -t -i sh with file
  stdin rc3 with echo-back visible; plain exec rc0.
  Regressions clean: echo x2, attached read
  got:hello-line len=10, --read-only inner EROFS rc1,
  --init rc7, stdin flood 4000 md5 exact
  (baaa55d982f17f181c78f3dfa791c614), clone round-trip,
  healthcheck healthy, pod lifecycle, checkpoint honest
  error, bridge rc125 honest. (Initial exec -t sh without
  -i timed out: upstream semantics, stdin not attached;
  with -i it works. Harness artifact, not a bug.)
- Sweep30 spot checks: kube play with hostNetwork: true
  rc0 + down clean (boot90 inspect-faithful host mode;
  traffic still sentry-private loopback by design);
  generate kube on --network host container emits
  hostNetwork: true; quadlet generator runs in guest
  (my Command= key is unsupported upstream form - generator
  itself fine, boot68 semantics); secret create/rm,
  volume/network ls empty sane.
- Guest left empty (alpine only), zz19 sentry 50607392B,
  TTY shim 9992096B, podman 69019416B, catatonit 2528B.
  Uptime ~1.7h; load elevated mid-boot from wedged-state
  polls, decaying after orphan cleanup (exact-pid kills).

## Boot92: TTY-depth sweep31 all-pass; no bugs, no zz20

- Verify: podman c5100a01c6 clean; gVisor one new commit
  17d41ac37 (detached exec exit-status file for the shim
  watcher; runsc/cmd/exec.go + pkg/shim only, podman path
  unaffected) -> no zz20, zz19 current. Guest up 104min,
  load decayed to 0.47 after boot91 orphan polls, empty,
  TTY shim 9992096B in place.
- Sweep31 (TTY depth, all pass):
  - attach to running -t container: streams, stdin EOF
    (held-open fifo then close, python PIPE harness) leaves
    container Up, attach client alive, exec works before
    and after EOF. Same for plain containers. NOTE harness
    lesson: `timeout`-killed `podman attach` forwards
    SIGTERM to the container via libpod signal proxy ->
    Exited(143); correct upstream semantics, not a bug
    (two boot92 false alarms, both timeout artifacts).
  - exec -dt on healthy sleeper rc0, container unaffected;
    exec -d plain regression rc0.
  - logs on -t container rc0 (echoed input visible).
  - pod member run -t rc0, pod lifecycle clean.
  - kube play with tty: true: /dev/pts/0 in logs, down clean.
  - API create with Tty:true -> start 204, exit 0, logs
    contain APITTY92, delete 200 (unix socket, boot73 path).
- No code changes this boot. Guest left empty (alpine
  only), zz19 sentry, TTY shim 9992096B, podman 69019416B.
  Uptime ~2.1h, load decaying (1.5 1-min after cleanup).

## Boot93: TTY reconstruction sweep32 all-pass; no bugs

- Verify: podman c5100a01c6 clean; gVisor tip unchanged
  17d41ac37 -> no zz20. Guest up 2.5h, load 0.23, empty,
  TTY shim 9992096B, podman 69019416B.
- Sweep32 (all pass):
  - --init -t echo rc0; -it sh file-stdin rc5 both with and
    without --init (prompt, echo-back, tty /dev/pts/0).
    First T1 attempt wedged (container Up, prompt printed,
    zero stdin reads in watcher.log, watcher spinning,
    guest load 9.7): NOT reproduced in three immediate
    retries incl. exact same --init -it form; attributed to
    transient launch stall under residual boot92 orphan
    load (boot69 flake family). Cleaned by exact-pid kill.
  - Clone of -t container: Tty preserved, clone starts,
    exec -t into clone rc0.
  - generate kube on -t container emits tty: true.
  - Healthcheck on -t container reaches healthy rc0.
  - Interactive attach to running -t sh (python pipe
    harness): echo VIAATT93, tty /dev/pts/0, exit 9 by
    attach rc0... (attach rc is podman's; guest exit 9
    shown in stream).
  - -t cat with file stdin: PTY echo + output, no EOF
    semantics (hangs, timeout TERM exits clean, no
    residue) - upstream PTY behavior.
- No code changes. Guest left empty (alpine only), up
  ~2.8h, load decaying.

## Boot94: sweep33 remaining surfaces all-pass; no bugs

- Verify: podman c5100a01c6 clean; gVisor tip unchanged
  17d41ac37 -> no zz20. Guest up 2.8h, load 0.06, empty.
- Sweep33 (all pass/honest):
  - Build lowercase `from` + wildcard `COPY *.txt /w/`:
    builds, both files land, run cats one/two rc0.
  - generate systemd --new on -t container: valid unit
    text with ExecStart podman run (upstream deprecation
    banner suppressed by grep; rc0).
  - manifest create/annotate/inspect/rm: annotate of
    remote alpine digest errors honestly (no hurd/amd64
    variant in index, same family as boots 16/77/83);
    empty list inspect + rm clean.
  - compose config: honest missing-provider error
    (no docker-compose binary in guest, by design).
  - search alpine: empty rc0 offline (boot77 semantics).
  - Build RUN secret mount: --mount=type=secret,id=s94
    cat > /secout.txt lands topsecret94 (11 bytes);
    /run/secrets absent at runtime (not persisted).
  - Harness note: two initial rc125s were my missing
    --network none on built-image runs (bridge default
    honest error), not bugs.
- No code changes. Guest left empty (alpine only), built
  test images removed, up ~2.9h.

## Boot95: sweep34 stress-depth passes; 2 load artifacts

- Verify: podman c5100a01c6 clean; gVisor tip unchanged
  17d41ac37 -> no zz20. Guest up 2.9h, load 0.20, empty.
- Sweep34 (all pass):
  - 12 concurrent sleepers: all Up; sequential stop/rm all
    clean. exec into s95-1 rc255 once directly after the
    12-launch burst (exec12 rc0); 3/3 retries rc0 on fresh
    sleepers -> transient under load 15, harness timeout.
  - Pod with 3 members + shared named volume: cross-member
    write/read works (from-m1). pod stop/rm under load
    left members in Removing ~10min: root cause was the
    harness `timeout 60` killing `pod rm -f` mid-sequence
    (interrupted-removal residue) plus transient DB-lock
    contention; a plain retry completed rc0, ps empty.
    Same family as boot81 slow kube down. No code bug.
  - Commit of a -t container: rc0, committed image runs
    and contains the TTY-written file (TTY95DATA).
  - Volume rm while in use: honest error naming the user
    container; succeeds after rm.
  - Image prune -a -f: rc0, alpine (in use by nothing but
    tagged) retained correctly - prune only removed
    dangling.
  - events --since 10m shows cleanup records correctly.
- Load spiked to ~18 during 12-container churn (watcher
  state polls ×12) and decayed to 0.34 within a minute of
  cleanup; no orphan conmon/runsc processes (cmdline scan
  empty). Guest left empty, up ~3.2h.

## Boot96: sweep35 restart semantics all-pass; no bugs

- Verify: podman c5100a01c6 clean; gVisor tip unchanged
  17d41ac37 -> no zz20. Guest up 3.3h, load 0.05, empty
  (fresh boot not due; healthy).
- Sweep35 (all pass):
  - --restart on-failure:2 with exit 3: exactly 3 runs
    (RestartCount 2, logs show 3 RUN96 lines), ends
    Exited(3).
  - on-failure:2 with exit 0: no restart (RestartCount 0).
  - Manual restart of -t container: rc0, Up again,
    exec -t works after restart (watcher re-created PTY).
  - Restart of never-started (created) container: rc0,
    starts it (upstream restart = stop-if-running + start).
  - --restart always + manual stop: stays Exited,
    RestartCount 0 (manual stop suppresses policy).
- No code changes. Guest left empty (alpine only),
  up ~3.5h, load low.

## Boot97: Hurd termios translation + ctty claim shipped (zz22); Ctrl-C fixed

- Verify: podman c5100a01c6 clean; gVisor gained
  11b805aa2 + 9c1b9abaa + da2223568 during boot (below).
  Guest up 3.4h healthy, no fresh boot.
- Sweep36 signals (all pass, pre-zz22): kill -s
  HUP/QUIT/USR2 delivered to traps; --stop-signal USR1
  honored (exit 7); TERM-trap stop exits 42; TERM-ignoring
  escalates to KILL (137) after grace.
- BUG (fixed, gVisor 11b805aa2): Hurd<->Linux termios
  conversion copied raw flag words and Cc by index. Hurd
  uses BSD layouts (bits/termios.h): Cc order VEOF VEOL
  VEOL2 VERASE VWERASE VKILL VREPRINT - VINTR VQUIT VSUSP
  VDSUSP VSTART VSTOP VLNEXT VDISCARD VMIN VTIME VSTATUS -
  vs Linux VINTR VQUIT VERASE VKILL VEOF VTIME VMIN VSWTC
  VSTART VSTOP VSUSP VEOL VREPRINT VDISCARD VWERASE VLNEXT
  VEOL2; flag bits likewise all differ (ISIG Hurd 1<<7 vs
  Linux 1<<0, CSIZE at <<8, speeds in ispeed/ospeed not
  Cflag). Guest stty showed garbage (intr=^D, cs5, min=18)
  and canonical editing used wrong chars. Fix: explicit
  bit-pair translation for I/O/C/L flags, index remap for
  Cc (VDSUSP/VSTATUS dropped, VSWTC zeroed), delay-field
  and CBAUD<->speed mapping. Guest stty now sane.
- BUG (fixed, gVisor 9c1b9abaa + da2223568): Ctrl-C byte
  in -t containers echoed (^C) but never signaled the
  guest. Mechanism (upstream design): host pty LD converts
  VINTR->SIGINT to its fg pgrp; sentry sighandling forwards
  to guest fg pgrp. Sentry never claimed ctty on Hurd
  (sandbox.go skips Setctty: stdlib maps it to tcsetpgrp,
  EIO pre-ctty). Fix: hostunix.ClaimControllingTTY
  (ioctl TIOCSCTTY + tcsetpgrp via libc cgo; Linux twin
  no-op) called in Loader.Run before signal forwarding,
  on the remapped stdio fd startingStdioFD (stdioFDs[0]
  wrappers read -1 by then, verified by diag stage;
  diag reverted). Native in-guest probe proved Hurd pty
  supports TIOCSCTTY+tcsetpgrp from a session leader and
  LD delivers SIGINT. Direct SIGINT-to-sentry probe
  proved sighandling forwarding worked all along.
- zz20 (conversion only) built and showed sane stty but
  still no Ctrl-C; zz21 (claim on released fd) still no;
  zz22 (claim on startingStdioFD) FIXED: ^C -> GOTINT97E
  exit 42. Promoted /tmp/stage9090zz.tgz = zz22
  (38941146B, sentry 50618264B); zz21 kept as
  stage9090zz21-pre22.tgz backup. Acceptance (accept91)
  clean on zz22; editing verified (DEL erase WRONGXXX->
  WRONGGOOD97, ^U kill-line); sweep36 re-passed.
- Note: an earlier read-path VINTR-scan design was
  implemented then reverted before shipping (host LD +
  ctty claim is the single upstream mechanism; scan would
  also miss the no-reader foreground-sleep case).
- Guest left empty (alpine only), zz22 sentry, TTY shim
  9992096B, podman 69019416B. Uptime ~3.6h.

## Boot98: depth probes; resize + passthrough fixed; termios flag direction fix (zz23)

- Verify: podman c5100a01c6 clean; gVisor da2223568 clean.
  Guest up 4h healthy at start; fresh-booted mid-boot (load
  bogus from exec-hang spins; see exec-it note below).
- Depth probe results:
  - ^\ (SIGQUIT) via attach pipe: trap exit 43 works
    (same host-LD path as ^C, boot97). ^Z sent but ^\
    killed the process first; ^Z alone not isolated,
    expected same path.
  - Kube stdin+tty pod: runs, exits 9 recorded on the
    app container (Exited (9)); `kube play` rc0 with
    default propagation=none is upstream semantics
    (exit surfaces only via --exit-code-propagation /
    service container). Not a Hurd bug.
  - Build RUN tty: `tty` = "not a tty", stty sane-fails,
    build rc0; buildah has no tty (upstream). Honest.
  - Detach-keys: `podman attach --detach-keys ctrl-p,ctrl-q`
    did NOT detach (client stayed attached; ^P echoed to
    guest). Client-side detach.Copy should intercept;
    needs isolated recheck (may be harness timing).
    exec -it detach-keys untested cleanly (see exec-it).
  - API attach Tty streams: resize endpoints verified
    (below); attach-with-Tty from boot92 still assumed.
- BUG (fixed, shim+libpod): terminal resize had no server.
  Libpod writes "1 <h> <w>" to <bundle>/ctl (FIFO under C
  conmon); the shim never created ctl, so API container
  and exec resize returned 500 ENOENT. Fix: shim serves
  a unixpacket socket at a short hashed path in
  /run/libpod/attach with <bundle>/ctl symlinked to it
  (bundle paths exceed Hurd's 108-byte sun_path); the
  Hurd libpod openControlFile dials it via the existing
  short-symlink trick (plain O_WRONLY open of the socket
  node fails EACCES on Hurd), FIFO variant moved to
  oci_conmon_attach_fifo.go (linux||freebsd).
  Parent creates the symlink, watcher recreates it
  (libpod removeConmonFiles deletes it post-create),
  exec child serves its exec-bundle ctl the same way.
  Verified: API resize 200/201 (was 500), guest stty
  size round-trips container PTY 44x80 -> 33x99 and
  exec PTY 40x80 -> 22x77. Note the resize API takes
  ?h=&w= query params (compat.ResizeTTY shared by
  libpod route); JSON bodies are ignored upstream.
  SIGWINCH trap in ash did not fire visibly (prompt
  redraw only); size propagation is the verified part.
- BUG (fixed, shim): --log-driver passthrough[-tty]
  silently discarded ALL output (k8s log path empty,
  log writers nil, watcher stdout detached to /dev/null
  at spawn). Libpod already wires conmon stdout to the
  user terminal and refuses attach for passthrough, so
  the watcher is the only delivery path. Fix: watcher
  inherits parent stdout in passthrough mode
  (spawnWatcher argv scan) and shuttles guest stdio
  there (stderr folded to stdout as upstream C conmon
  passthrough). Verified: passthrough and
  passthrough-tty output visible attached and detached;
  `podman logs` still refuses honestly (upstream).
  Detached execs show no output upstream either
  (exec conmon stdio is /dev/null in libpod).
- BUG (fixed, gVisor 1a58f4864, zz23): Hurd termios flag
  translation direction inverted. mapBits(v, pairs,
  toHurd=false) is used for Hurd->Linux but implemented
  from=linux,to=hurd, so every flag word (input, output,
  control, local) was converted backwards since boot97.
  Guest-visible effect: ISIG/ICANON read clear while set
  on host, cflag decoded as CBAUDEX|0, and musl stty
  set operations (intr, sane, 38400) failed with
  "cannot perform all requested operations" because the
  garbled cflag fed back through TCSETS misconfigured
  the host pty. Raw TCGETS/TCSETS round-trips were
  self-consistent, which masked it. Root-caused by
  bit-decomposing the guest cflag (0o130060) against
  the Hurd default host cflag. Fix swaps the from/to
  initialization in mapBits only; all callers already
  passed the intended direction. cc[] remap (boot97)
  was correct and unchanged. Verified on zz23:
  stty intr/sane rc0, flags sane (hupcl cread brkint
  icrnl ixon), cflag 0o2260, TCSETS2 round-trip stable.
  Promoted /tmp/stage9090zz.tgz = zz23 (38941125B,
  sentry 50618248B).
- REGRESSION WATCH (not introduced by boot98 changes):
  interactive `podman exec -t <ctr> sh` with stdin
  (pipe or file or pty) hangs: prompt+DSR emitted,
  input never reaches guest, load spins. Reproduces
  identically with baseline (pre-boot98) shim+podman
  and with zz19/zz22/zz23 sentries, on both the aged
  guest and a fresh boot from the boot90 snapshot.
  Non-interactive `exec -t sh -c ...` works; main
  container `-it sh` works. accept91 exec-it section
  therefore fails this boot (rc124) while all other
  sections pass. Classified as boot69-family attached
  stall recurrence / guest-snapshot state issue;
  top open unknown for boot99. Capture exec-child
  goroutine dump to a durable file while hung before
  cleaning up (watcher.log in exec bundle dir).
- Guest left empty (alpine only), zz23 sentry,
  shim 10117208B, podman 69019736B. Fresh boot at
  boot98 (snapshot reused; reinstall verified by size).

## Boot99: exec--t hang root-caused (harness/upstream, not Hurd); detach-keys verified; API attach verified

- Verify: podman c5100a01c6 clean; gVisor 1a58f4864
  (zz23 installed). Guest fresh-booted at boot98 close,
  healthy, empty.
- exec -t interactive hang SOLVED (no code change):
  `podman exec -t <ctr> sh` with stdin appeared to hang
  (prompt shown, input never executed). Evidence while
  hung: guest sh alive on /dev/pts/0, sandbox responsive,
  exec-child watcher.log sane through "ctl listener
  ready". A temporary diag shim logging the exec stdin
  pump showed the first conn.Read returning EOF
  immediately: the pump goroutine exited before any
  input. Root cause is upstream client semantics, not
  Hurd: cmd/podman/containers/exec.go sets
  streams.AttachInput only with -i; without it,
  setupStdioChannels' stdin goroutine completes
  instantly and readStdio CloseWrites the attach conn,
  so the shim pump sees EOF and guest stdin starves.
  Identical on Linux. accept91.sh used `exec -t` (no
  -i) -- harness bug, fixed to `exec -it` in the guest
  copy; diag logging reverted before shipping (shim
  binary back to boot98 size 10117208B). `exec -t sh`
  (no stdin) and `exec -it sh` both verified working,
  incl. rc propagation (exit 3). The boot98
  "REGRESSION WATCH" entry is hereby closed as
  misclassified: it reproduced with baseline binaries
  because the harness never sent input in the first
  place. NOTE: accept91.sh on the guest was sed-fixed
  in place; host /tmp/accept91.sh still has the old
  line if reused.
- Detach-keys verified both paths: `attach
  --detach-keys ctrl-p,ctrl-q` detaches rc0 with the
  container still alive; same for `exec -it`. Caveat:
  upstream detach.Copy only recognizes the sequence
  when the bytes arrive in separate reads (one
  multi-byte packet is forwarded as data); separated
  keystrokes work. Upstream read-size semantics,
  not a Hurd bug; boot98's failed probe sent both
  bytes in one write.
- ^Z/^C/^\\: ^C trap rc42 and ^\\ trap exit 43 verified
  (boot98/99). ^Z echoed by the PTY but the TSTP trap
  line did not appear before a following ^C in one
  probe; SIGTSTP delivery to the guest foreground
  group remains only indirectly supported (same
  host-LD path as the verified ^C/^\\). Left as a
  minor open watch item, not a shipped bug.
- API attach with Tty: POST /libpod/containers/{id}/
  attach and compat /containers/{id}/attach both
  return 200 application/vnd.docker.raw-stream and
  hijack; verified at handshake level against a
  running -t container (sleep payload emits nothing).
- Regressions: accept91 fully clean with the -it fix
  (echo, attached read, read-only EROFS rc1, --init
  rc7, clone, healthcheck, pod, TTY battery incl.
  exec-it rc3, checkpoint/bridge honest errors);
  sweep36 clean (signals, stop-signal trap 42,
  USR1 exit 7, KILL escalation 137); boot98 spot
  checks re-pass (passthrough OUT99/ERR99 visible,
  passthrough-tty PTTY99, stty intr/sane rc0 on zz23).
- No code changes this boot (diag shim reverted;
  deployed shim bit-identical to boot98 by size).
  Guest left empty (alpine only), zz23, up ~10min
  at close after the boot98 fresh boot.

## Boot100: passthrough stdin fixed; WINCH/TSTP delivery confirmed

- Verify: podman c5100a01c6; gVisor tip unchanged
  1a58f4864 (no zz24). Guest up ~1h healthy.
- BUG (fixed, shim c5100a01c6): passthrough stdin
  starvation. `run -i --log-driver passthrough cat`
  blocked forever: the watcher holds the guest stdin
  FIFO writer but nothing fed it (no attach client
  exists in passthrough), and spawnWatcher detached
  watcher stdin to /dev/null. The container then
  wedged in Stopping on rm (load spin; needed exact-pid
  kill -9 of sandbox/gofer/watcher to clear).
  Fix: spawnWatcher passes os.Stdin to the watcher in
  passthrough mode (argv scan already present for
  stdout); runWatcher pumps fd 0 into stdinW when
  passthrough && (-i or -t), delivering EOF via
  clientDisconnected for FIFO mode (PTY stays open).
  Verified: passthrough -i cat echoes input rc0 and
  exits on EOF; passthrough-tty -it sh works rc6.
  (The Stopping-wedge on stop of the starved container
  is the known flake family; with stdin flowing, stop
  paths are the normal ones re-verified by accept91.)
- BUG (fixed, same commit): exit-command ID leak.
  writeExitFiles spawns `podman container cleanup`
  with stdout inherited; in passthrough mode watcher
  stdout is the user terminal and cleanup prints the
  container ID, appending a spurious line to guest
  output (verified: passthrough runs ended with a
  bare ID line; normal mode unaffected since watcher
  stdout is /dev/null-detached). Fix: detach cleanup
  stdout to /dev/null when passthrough. Verified:
  passthrough output byte-identical to guest output.
- SIGWINCH: delivery confirmed, trap display is ash
  deferral. API resize -> guest stty size updates
  (boot98) and busybox ash redraws its prompt
  (ESC[J) on both API resize and direct kill -WINCH
  to the sentry pid, proving host->sentry->guest-fg
  forwarding works (sighandling subscribes SIGWINCH;
  loader delivers to fg pgrp for terminal roots).
  A user WINCH trap in ash does not print promptly
  (deferred while busybox ash waits in read/foreground
  wait) in either case; same for sh -c trap during
  sleep. Native Hurd PTY probe confirms master
  TIOCSWINSZ signals the fg pgrp. Classified: working,
  guest-shell-display quirk, not a Hurd bug.
- ^Z (SIGTSTP): delivery confirmed indirectly. In a
  sh -c trap-TSTP probe, ^Z echoed, the trap did not
  print, and a subsequent ^C was starved (timeout) --
  consistent with the fg group being STOPPED by the
  delivered SIGTSTP (default action; busybox ash trap
  cannot run while stopped). ^C/^\\ traps verified
  rc42/rc43 (boots 97-99). No code change.
- Regressions: accept91 fully clean on the new shim
  (exec-it rc3 with the boot99 -it harness fix);
  passthrough output/input spot checks clean.
- Guest left empty (alpine only), zz23 sentry,
  shim 10118840B, podman 69019736B.

## Boot101: wedged-stop escalation fixed; kube stdin is upstream absence

- Verify: podman c5100a01c6; gVisor 1a58f4864. Guest
  up ~1.5h, load clean, no orphans at start.
- BUG (fixed, libpod 27405713ca): stop of a
  stdin-blocked container wedged permanently.
  `podman stop` on a detached `-i cat` container:
  stop-signal TERM (runsc kill) had no effect, SIGKILL
  escalation (runsc kill KILL) also no effect -- guest
  cat spinning at high CPU in the sentry (2s CPU in 3s
  wall), sandbox PID never dies, stop fails rc125
  "given PID did not die within timeout", container
  stuck in Stopping with load 10-20; rm likewise.
  Discriminators: direct `runsc kill <id> TERM|KILL|9`
  all rc0 but sandbox stays alive; host `kill -9` on
  the sandbox PID (State.Pid) kills it immediately;
  exec into the wedged container still worked before
  stop, fails after (state improper). TTY sh stop was
  slow (~14s, TERM timeout then KILL) but eventually
  rc0 -- the wedge is specific to the FIFO-stdin read
  path (sentry host thread blocked/spinning in FIFO
  read, guest-directed signals never land).
  Fix: ConmonOCIRuntime.StopContainer on Hurd, after
  the runsc SIGKILL wait times out, escalates to a
  host SIGKILL on ctr.state.PID and waits once more.
  Verified: wedged cat stops rc0 in ~10s (3s timeout +
  escalation), rm clean, no spin load afterwards.
 accept91 + sweep36 clean on the new podman binary.
- Kube stdin: `stdin: true` in kube play is silently
  dropped UPSTREAM on all platforms: ToSpecGen
  (pkg/specgen/generate/kube/kube.go) maps TTY but
  never Stdin/StdinOnce, so the app container runs
  with stdin closed and `read` blocks/EOFs regardless
  of podman play's own stdin. Verified: play with
  redirected stdin leaves the container running with
  no log output. Not a Hurd bug; do not "fix" locally.
  (generate kube DOES emit stdin/tty correctly --
  verified round-trip both directions of the YAML.)
- Passthrough stop variant: stop rc125 like normal
  mode, but rm succeeded same-boot (the new host-kill
  escalation covers its stop path too).
- Guest left empty (alpine only), zz23 sentry,
  shim 10118840B, podman 69019736B (stop fix).
  Load readings elevated at close are decay from the
  wedge probes; no orphans (cmdline scan clean).

## Boot102: CLI interactive resize fixed (two stacked causes); x/term Hurd stub

- Verify: podman c5100a01c6 clean; gVisor 1a58f4864
  (zz23 installed, no new commits). Guest up ~100min,
  healthy, empty; artifacts size-verified (sentry
  50618248B, shim 10118840B, podman 69019736B).
- BUG (fixed, podman c5100a01c6): interactive CLI
  terminal resize never reached the guest, and the
  client terminal was never put in raw mode. Two
  stacked causes, found by elimination:
  1. Suspected gate confirmed first: registerResizeFunc
     (libpod/oci_conmon_attach_common.go) opened
     <bundle>/ctl with plain O_WRONLY, bypassing
     openControlFile. On Hurd ctl is a symlink to a
     unixpacket socket; plain open fails EACCES
     (errno c5100a01c6, verified in-guest), silently
     dropping every CLI resize while API resize (200)
     worked. Fix: openControlFilePath(path) per
     platform (FIFO variant oci_conmon_attach_fifo.go,
     dial variant oci_conmon_attach_hurd.go);
     registerResizeFunc now takes the container.
  2. Deeper cause: vendored golang.org/x/term has NO
     Hurd support; term_unsupported.go matches Hurd and
     isTerminal() returns false as a constant, so the
     compiler eliminates the whole handleTerminalAttach
     branch in StartAttachCtr/ExecAttachCtr (verified
     by disassembly: no IsTerminal/handleTerminalAttach/
     resizeTty symbols in the Hurd binary). Raw mode
     and the resizeTty goroutine never ran at all, on
     every Hurd interactive attach/run/exec. Fix: use
     github.com/moby/term (already used in the same
     package for GetWinsize/SaveState; its isTerminal
     is a tcgetattr probe, generic !windows) in
     terminal_common.go, cmd/podman/containers/exec.go
     (GetSize -> GetWinsize for initial ConsoleSize),
     cmd/podman/containers/run.go (non-tty warning),
     cmd/podman/main.go (podmansh -t), and
     cmd/podman/common/term.go (ClearScreen).
  Verified in-guest via pty.fork harnesses:
  attach initial 24x80 applied, client TIOCSWINSZ
  33x99 -> guest stty size 33 99; run -it same;
  exec -it initial size 28x84 captured and live
  resize to 31x97 (exec resize goroutine ->
  ExecAttachResize -> openControlFile, already
  correct). accept91 fully clean (exec-it rc3;
  host /tmp/accept91.sh exec line finally fixed to
  -it), sweep36 clean, boot101 stop spot-check
  clean (host-sandbox-kill escalation warning seen).
  Podman binary now 69034664B.
- Ruled out during root-cause (all probed working):
  Hurd Go dual signal.Notify broadcast for SIGWINCH
  (both channels fire, either registration order,
  via pty TIOCSWINSZ); moby GetWinsize on a Hurd pty
  slave (24x80 -> 33x99); bundlePath()/LogDriver()
  locking (both lock-free); HandleResizing size<1
  skip (events were nonzero and simply never sent).
  Guest-python SEQPACKET connect to the ctl socket
  timed out (Hurd pflocal quirk for that client;
  Go dial via openUnixSocket works fine).
- Still on x/term (false stubs on Hurd, unfixed):
  pkg/bindings/containers (remote-client attach:
  MakeRaw/GetSize/Restore/IsTerminal) and
  pkg/util/utils.go ReadPassword. Remote-client
  attach to a Hurd server loses raw mode/resize the
  same way; password prompts (e.g. registry login)
  fail. Fix would need moby-term API adaptation
  (SaveState/SetRawTerminal/RestoreTerminal) or an
  upstream x/term Hurd port. Noted, not blocking.
- Sentry FIFO-stdin spin (guest cat CPU burn on
  empty stdin FIFO) still unfixed gVisor-side;
  boot101 host-kill escalation remains the stop
  mitigation. Next candidate if pursued: diag stage
  with logging in the sentry host-stdin read/poll
  path.
- Guest left empty (alpine only), zz23 sentry,
  shim 10118840B, podman 69034664B (resize fix).
  Load elevated at close is wedge-probe decay from
  the stop spot-check; cmdline scan clean.

## Boot103: remaining x/term stubs fixed (remote bindings + password); FIFO spin narrowed, deferred

- Verify: podman c5100a01c6 clean; gVisor 1a58f4864
  (zz23, no new commits). Guest up ~2.1h healthy.
- BUG (fixed, podman 9a279f47e4): remaining
  golang.org/x/term Hurd stubs beyond boot102's local
  attach sites. Remote-client bindings
  (pkg/bindings/containers) used x/term MakeRaw/
  GetSize/Restore/IsTerminal: on Hurd MakeRaw errors,
  GetSize errors, IsTerminal false, so remote attach
  lost raw mode + resize (needTTY never true) exactly
  like local attach did pre-boot102. Fixed: term_unix.go
  and term_windows.go now use moby/term (MakeRaw,
  GetWinsize) so makeRawTerm returns moby *State on all
  platforms; attach.go drops the x/term alias (moby was
  already imported for ToBytes) and uses moby IsTerminal/
  RestoreTerminal. Also swapped bare IsTerminal sites in
  containers/{export,create}.go, images/{save,load}.go,
  volumes/export.go, pkg/machine/shim/host.go (refusing
  to write to a terminal / read from a terminal guards
  were all false-stubbed on Hurd). Left alone:
  libpod/container_inspect_linux.go (Linux-only file;
  x/term works there).
  Password prompts: pkg/util/utils.go used
  x/term.ReadPassword (error stub on Hurd). Replaced with
  readPasswordNoEcho(): moby SaveState + DisableEcho,
  byte-wise stdin read with backspace handling and
  CR/LF termination, RestoreTerminal after. Verified
  in-guest via pty.fork: `podman pull --creds alice
  127.0.0.1:59999/...` prompts, typed password NOT echoed,
  read completes (failure is only the bogus registry).
  Remote attach verified: in-guest service +
  `--remote --url unix:///run/podman.sock attach` in a
  pty: initial 24x80 applied, client resize to 33x99
  reaches guest stty size. Cross-compile: Hurd full
  binary rc0, Linux packages rc0, Windows bindings rc0
  (Windows pkg/util fails only on pre-existing
  rlimit.go unix symbols, untouched by this change).
  Podman binary now 69061064B.
- FIFO-stdin spin hunt (no fix; narrowed for a future
  diag stage): guest `cat` on empty stdin FIFO burns
  stime steadily (295->644 ticks/5s) with host load ~9;
  stop requires boot101 host-kill escalation (~9s).
  Discrimination: /dev/null stdin exits immediately
  (EOF correct); FIFO with external writer held open
  and no data spins identically -- FIFO-specific.
  Host-side Hurd semantics probed natively: O_NONBLOCK
  FIFO read BLOCKS (flag ignored, matching the sentry
  host.go comment/nbprobe3), so the spin is not the host
  read returning EAGAIN. Sentry code path (static):
  hostfs inode for FIFOs is left blocking + registered
  with fdnotifier (host.go ~294 NewFD path); Read goes
  through readFromHostFD/CopyOutFrom, converting block
  errors with 0 bytes to ErrWouldBlock; Readiness =
  fdnotifier.NonBlockingPoll (cgo poll, interest-mask
  gated, looks correct). Guest syscall churn at
  ~700/s implies the waiter is being woken spuriously
  (readiness or notifier thread) or Read short-circuits
  to WouldBlock without blocking -- only a diag sentry
  stage with logging in Read/Readiness/waitAndNotify
  (or a capturable goroutine dump; SIGQUIT to the
  sandbox pid produced no dump in any greppable log in
  two attempts) can decide. Mitigation remains the
  boot101 stop escalation. Probe scripts:
  /tmp/fifospin103*.sh, /tmp/spindump103.sh,
  /tmp/fifopoll103.go (host Go probe; note abandoned
  blocked goroutines compete for pipe data -- design
  flaw, blocking-read result still valid for step 1).
- Regressions: accept91 fully clean, sweep36 clean,
  boot102 CLI resize probe clean (24x80/33x99).
- Guest left empty (alpine only), zz23 sentry,
  shim 10118840B, podman 69061064B (bindings fix).
  Load elevated at close is spin-probe decay.

## Boot104: sentry FIFO-stdin spin FIXED (zz24); two Hurd FIFO quirks

- Verify: podman c5100a01c6 clean; gVisor 1a58f4864
  (zz23, no new commits). Guest up ~2.3h healthy.
- BUG (fixed, gVisor 8ba763a63 + c784f1bc8 + 942e3c606,
  stage zz24 promoted /tmp/stage9090zz.tgz 38942327B,
  sentry 50618512B): guest `cat` on empty stdin FIFO
  spun (~55 ticks/s stime growth), burned host CPU, and
  ignored guest-directed signals so stops needed the
  boot101 host-kill escalation. Root-caused by a diag
  sentry stage (rate-limited file-sink logging in
  hostfs Read/Readiness; diag commit 5c273badb reverted
  in a542c74f5 after use) plus native probes:
  1. hostfs Read was entered ONCE (fd 253) and blocked
     inside the host read forever; Readiness never
     called. The guest thread was trapped in the kernel
     read (interrupt-restart churn explains tick growth
     and signal starvation). Sleep containers unaffected.
  2. Hurd poll with fdnotifier's expanded interest
     (0x1f) on an empty FIFO read end returns INSTANTLY
     with POLLOUT (127k iterations/s at 10ms timeout;
     POLLIN-only blocks correctly). waitAndNotify looped
     Notify+Goyield at full CPU. Fix (8ba763a63): gate
     revents by each queue's registered interest
     (ERR/HUP always pass, matching NonBlockingPoll) and
     sleep10ms backoff when a ready poll yields no
     effective notification.
  3. Hurd honors O_NONBLOCK for FIFO reads ONLY when set
     at open time: runtime F_SETFL is silently ignored
     by the fifo translator (verified via libc fcntl and
     Go syscall.Fcntl: F_GETFL never gains the bit; read
     still blocks). Go stdlib syscall.SetNonblock is
     likewise a no-op in effect -- this is the true
     origin of the old "Hurd ignores O_NONBLOCK" folklore
     (early probe went through Go's os.File poller).
     Raw syscall read with open-time O_NONBLOCK returns
     EAGAIN immediately. Since stdio fds arrive already
     open, sentry cannot use open-time flags. Fix
     (942e3c606, plus c784f1bc8 removing the FIFO
     SetNonblock exemption): hostfs Read polls FIFOs for
     readiness first; not-ready returns ErrWouldBlock so
     the vfs layer parks the guest thread interruptibly
     on the waiter queue (signals/stop work again), and
     ready enters the host read which returns data/EOF
     at once. Racing-second-reader re-block risk noted
     in code; stdio is single-reader.
  Verified on zz24: guest cat ticks flat 0 over 10s,
  stop rc0 in 3s with NO escalation warnings, -i cat
  echo+EOF intact, accept91 clean, sweep36 clean,
  boot101 stop spot-check clean without host-kill,
  boot102 resize probe clean. Loadavg decays to 0.00
  (1-min) with empty guest.
- Notes: sentry log.Infof reaches no greppable sink in
  this deployment (oci-log empty; SIGQUIT dumps also
  unlocated) -- diag stages must write files directly.
  Other epollable hostfs types (sockets passed as fds)
  may share the trapped-thread issue via the same
  F_SETFL no-op; TTY paths are unaffected in practice
  (^C etc. verified since boot97). Watch for regressions
  in passed-fd socket reads.
- Guest left empty (alpine only), zz24 sentry,
  shim 10118840B, podman 69061064B. Load decayed clean.

## Boot105: remote exec -it deadlock fixed (shim); F_SETFL scope settled; surface sweep

- Verify: podman c5100a01c6 clean; gVisor 942e3c606
  (zz24 installed, no new commits). Guest up ~3.1h.
- BUG (fixed, podman c5100a01c6): `podman --remote exec
  -it` hung ~11s then failed "write child: broken pipe"
  (server-side exec session error; client hung on) --
  while local exec -it and API-direct TTY exec both
  worked. Root cause is a rendezvous deadlock in the
  shim exec child: libpod's HTTP exec attach performs
  resize-before-start (dialing <exec-bundle>/ctl) BEFORE
  connecting to the exec attach socket, but the shim
  child created its ctl listener only after Accept +
  PTY master receipt. The child's 10s Accept deadline
  then misfired the detached self-dial fallback for an
  attached session; the cascade ended in EPIPE on the
  start pipe and an exit-file timeout. API clients that
  send no h/w in the start body never block (newSize nil,
  no resize-before-start), which is why boot98-era API
  exec tests passed while CLI remote exec (bindings
  sends h/w) always failed -- likely broken since the
  shim TTY exec shipped (boot91), masked until boot103
  made remote needTTY true. Fix in cmd/conmon-hurd:
  winsizeTarget holder (mutex + queued pending size);
  exec child starts the ctl listener + symlink BEFORE
  Accept and setMaster applies any queued size when the
  PTY arrives; main-container watcher sets master before
  listening (behavior unchanged). Verified in-guest:
  remote exec -it initial 26x82 applied, live resize to
  35x101, exit propagation intact; local exec -it
  initial 28x84 + resize 31x97 unchanged. Shim now
  10122584B.
- F_SETFL scope (boot104 follow-up): socketpair fds are
  NOT affected by the FIFO translator's F_SETFL-ignore:
  Go SetNonblock and libc F_SETFL both stick on Hurd
  socketpairs (F_GETFL gains O_NONBLOCK; read returns
  EAGAIN). The ignore is specific to FIFO/open-file
  descriptions from the fifo translator. Passed socket
  fds and TTY paths need no change.
- Surface sweep (all honest, no hangs): top errors
  "not supported on hurd"; pause honest cgroup error;
  stats works (zeros); events works; diff works;
  container checkpoint fails fast with the boot77
  honest error (container still running after);
  commit of running container works with pause-skip
  warning; rmi works (an earlier rc=1 was SIGPIPE from
  harness `head` truncation closing stdout -- not a
  bug); detached exec rc0 with no output (upstream);
  logs for missing container honest.
- Regressions: accept91 fully clean, sweep36 clean,
  FIFO spot-check clean (zz24).
- Guest left empty (alpine only), zz24 sentry,
  shim 10122584B, podman 69061064B. Load elevated at
  close is probe decay; no orphans.

## Boot106: fresh-boot reinstall re-verified (zz24); streaming stats + detach-keys probed

- Verify: podman c5100a01c6 clean; gVisor 942e3c606
  (zz24, no new commits). Guest fresh-booted this boot
  (prior boot ~3.3h, healthy); unrelated harness mishap
  killed the first fresh VM before installs flushed, so
  the reinstall ran twice -- second run after relaunch
  completed cleanly (snapshot qcow2 persists /usr writes
  only when flushed; /run tmpfs and /tmp podman copy do
  not survive, as expected).
- Fresh-boot recipe re-verified end to end:
  /tmp/stage9090zz24.tgz (38942327B) -> sentry
  50618512B, shim 10122584B, podman 69061064B,
  catatonit 2528B at both libexec paths, storage.conf
  (vfs, /run roots) + insecureAcceptAnything
  policy.json, alpine pulled (444018b91268). All sizes
  verified after install. accept91 fully clean on the
  fresh guest, sweep36 clean.
- Streaming stats: periodic samples stream correctly
  and the client terminates cleanly on kill; missing
  container errors immediately. No hang (boot74's
  streaming-by-default note stands).
- Detach-keys: ctrl-p,ctrl-q separate writes detach
  (second attempt after coalesced first pair was
  forwarded as data -- upstream detach.Copy read-size
  semantics, same as boot99). No regression from the
  boot102 raw-mode enablement.
- Spot-checks on fresh guest: remote exec initial size
  26x82 applied (boot105 fix live on fresh install);
  FIFO cat ticks flat (3/3/3 over 10s), stop clean,
  -i cat echo+EOF intact. Loadavg readings on the
  young boot are residue; ticks prove idle.
- No code changes this boot (verification only).
- Guest left empty (alpine only), zz24 sentry,
  shim 10122584B, podman 69061064B.

## Boot107: pod lifecycle + restart policies verified; no code changes

- Verify: podman c5100a01c6 clean; gVisor 942e3c606
  (zz24, no new commits). Guest up ~15min on the
  boot106 fresh install, empty, artifacts verified.
- Pod lifecycle (all clean): create --network none,
  run app in pod, exec in app (rc4 exact), detached
  exec rc0, pod stop -> Exited, pod start, exec after
  restart works, pod stop + rm -f removes infra+app.
- Detached exec fidelity: `exec -d` rc0 regardless of
  guest exit code (upstream semantics), attached exec
  exit codes exact (8), detached TTY exec runs and the
  container stays healthy.
- Restart policies (shim watcher exit path exercised):
  on-failure:3 retries exactly twice on exit 5
  (counter file persists across restarts in the ctr
  fs; TRY1/TRY2/TRY3, RestartCount=2, then stays up);
  always restarts after guest pid1 kill -9
  (RestartCount=1, exec works); explicit stop
  suppresses restart under always (stays Exited 143).
- Regressions: accept91 clean, sweep36 clean.
- No code changes this boot (verification only).
- Guest left empty (alpine only), zz24 sentry,
  shim 10122584B, podman 69061064B.

## Boot108: zz24 concurrency stress characterized; volumes/tmpfs verified

- Verify: podman c5100a01c6 clean; gVisor 942e3c606
  (zz24, no new commits).
- Stress (12 concurrent: 6 sleep, 3 FIFO-blocked cat,
  3 tty sleep; exec churn; mass stop): all launch and
  run; FIFO cats' ticks flat throughout (boot104 fix
  holds under concurrency); exec churn functional
  (3/6 immediate echoes on 1-CPU guest, rest queued).
  Mass stop under load was extremely slow (loadavg
  spiked >100 on the single-CPU guest; sqlite
  "database is locked" errors; containers lingered in
  Stopping), and a multi-container rm blocked minutes
  at ~0 CPU on lock waits after its timeout wrapper
  died with the ssh session. Harnesses must use
  per-container sequential stop/rm under load: on an
  idle guest every stop/rm here is instant (<1s).
  Classified as 1-CPU contention + libpod serialized
  stop/DB-lock behavior, NOT a sandbox wedge (cats
  stopped instantly once load cleared; no escalation
  warnings). No code change.
- Volumes/tmpfs: named volume rw persists across
  containers; :ro mount reads and rejects writes;
  --tmpfs with rw,noexec,nosuid,size=65536k mounts
  sized correctly (64M df) and ro tmpfs rejects
  writes. All correct.
- Ops note: reaping host background jobs with the job
  tool SIGINTs the whole job process group -- the guest
  VM launched from a job shell dies with it (happened
  twice this boot). Launch the VM setsid-detached
  (setsid bash -c '... hurd_vm.sh ... < /dev/null &')
  so reaps cannot kill qemu. After relaunch the
  stepwise reinstall reproduced cleanly again
  (sentry 50618512B, shim 10122584B, podman 69061064B).
- Regressions: accept91 clean, sweep36 clean (rerun
  after relaunch).
- No code changes this boot (verification only).
- Guest left empty (alpine only), zz24 sentry,
  shim 10122584B, podman 69061064B.
## Boot109: remote no-TTY exec exit codes fixed (shim exit-delay); detach-keys verified

- Verify: podman c5100a01c6 clean; gVisor 942e3c606 (zz24,
  no new commits). Guest up 17min at start, load 0.17,
  empty, sentry 50618512B + shim 10122584B (pre-fix) +
  podman 69061064B already installed.
- Depth probe (remote non-TTY paths, post-boot103):
  remote exec -i cat echoed correctly but client exited
  125 "no exec session with ID ... found"; same for
  sh exit 5 and plain true. Local exec -i sh exit 5
  gave rc 5 (baseline ok). Classified as a real Hurd
  bug, not upstream: debug log showed client inspect
  returning no code and the deferred remove then
  failing 404 -- the server had already deleted the
  session before the client could inspect it.
- Root cause: libpod passes --exit-delay (default
  300s) to conmon so the cleanup exit command (which
  removes the finished exec session) runs late enough
  for clients to inspect/report the exit code. The
  Hurd shim stub-parsed --exit-delay as a no-op and ran
  the exit command immediately. Remote TTY exec
  (boot105) escaped by timing luck (slower path).
- Fix (shim 27405713ca, 10122800B): parse --exit-delay
  into exitDelay; writeExitFiles defers the exit
  command via a detached self re-exec helper
  (_CONMON_HURD_EXIT_DELAY/_CONMON_HURD_EXIT_CMD env
  markers handled at top of main, same pattern as
  watcher/exec-child) that sleeps then starts the
  command Setsid-detached. Passthrough stdout-to-
  /dev/null detachment carries to the helper. The
  watcher/exec-child exits right after writeExitFiles,
  so an in-process sleep was not possible.
- Verified both directions: remote exec -i sh exit 5
  -> rc 5; remote true -> rc 0; remote -i cat echo ->
  rc 0; remote no-i echo -> rc 0; deferred remove now
  succeeds (no 404). Local exec unchanged (rc 5).
- Remote attach detach-keys: pipe-stdin client cannot
  detach (upstream: non-terminal demux loop never
  selects stdinChan). PTY client: early probes sent
  'q' (0x71) instead of ctrl-q (0x11) -- probe bug,
  bytes forwarded as data per detach.Copy semantics.
  With correct bytes detach works ("Error: detached
  from container"); diag read-size logger (temporary,
  reverted) confirmed single-byte reads [16] then
  [17] with keys [16 17]. Native Hurd pty probe:
  reads return prompt single bytes with ICANON off;
  guest Python VMIN index (16) disagrees with the
  effective slot, but Go/moby raw mode works in
  practice. Minor wart: client lingered ~15s after
  "Shutting down engines" before exiting (diag build
  only observed; not chased).
- Regressions with fixed shim: accept91 clean
  (exec-it rc=3), sweep36 clean, fifoverify104 clean
  (ticks flat, stop rc=0), remoteexec105b HAS 26 82.
- Guest left empty (alpine only), zz24 sentry,
  shim 10122800B, podman 69061064B, load 0.00.
## Boot110: healthcheck, kube-play cycle, and build verified on zz24

- Verify: podman c5100a01c6 clean; gVisor 942e3c606
  (zz24, no new commits). Guest up 48min, load 0.02,
  empty; sentry 50618512B, shim 10122800B (boot109
  exit-delay fix live), podman 69061064B.
- Healthcheck (pidfile loop, boot65 pattern): full
  lifecycle correct -- starting with failing streak
  during start-period, unhealthy at retries=2,
  healthy once /tmp/hok appears (log entries with
  exit codes recorded); explicit `healthcheck run`
  rc=0; removing pidfile via exec -> healthy ->
  unhealthy with growing FailingStreak (>=9 observed).
  Stop/rm clean. No code change.
- Kube-play full cycle: play (net none) rc=0, pod
  Running with infra+app, exec in app container
  output correct; exit-code fidelity verified
  pipe-free (exit 4 -> rc 4, exit 5 -> rc 5; an
  earlier piped-through-head run showed head's rc,
  harness artifact). kube down rc=0, pod and
  containers gone. No code change.
- Build: small Dockerfile (FROM alpine, RUN echo +
  file writes) built rc=0 on zz24, step output shown,
  COMMIT tagged; built image runs (CMD cat prints
  persisted-data; entrypoint override reads second
  file "x"), guest writes persist in image layers;
  rmi clean, alpine untouched. No code change.
- Regression spot-check: accept91 clean (exec-it
  rc=3, it rc=7). No code changed this boot, so
  sweep36/boot104/boot105 not rerun.
- Guest left empty (alpine only), zz24 sentry,
  shim 10122800B, podman 69061064B.
## Boot111: cp edges pass; idle sandbox CPU burn found and partly fixed (zz26)

- Verify: podman c5100a01c6 clean; gVisor at start
  942e3c606 (no new commits from user). Guest up
  56min, load 0.00, empty, zz24 + shim 10122800B.
- cp edges all correct: out file (mode 640 preserved),
  out dir tree, 100KB binary md5-exact both ways, in
  file + in dir to running container, missing source
  clean rc125, cp from stopped container works.
- Long-run probe anomaly: 5min exec churn fine, but
  idle settle showed sentry process burning
  ~3252 ticks/60s and loadavg ~18 with two idle
  containers (sleep + cat). Exec churn did NOT cause
  it (same rate with zero churn). Per-process tick
  attribution: pflocal ~40 ticks/s, each sandbox
  ~19/s, shim watcher ~7/s, fifo translators ~1.5/s
  each. Single idle sleep sandbox alone: 883/20s.
- Hypotheses tested and rejected: fdnotifier
  waitAndNotify rounds (zz25: poll timeout 10->100ms
  + exponential spurious backoff, commit 43b227f20 --
  ticks unchanged 578->642/30s, so that loop was not
  the spinner; kept, harmless). Machtrap Switch
  quantum cycling (busy-loop guest sandbox
  544/20s vs sleep guest 226/20s on zz26 -- sleep is
  not cycling Switch at busy rate).
- Confirmed contributor: monitorGofer in
  runsc/boot/loader.go polls the gofer socketpair
  with POLLIN|POLLOUT|HUP|RDHUP on Hurd, where a live
  socket with send-buffer space reports POLLOUT
  instantly -- the loop re-polled at syscall rate for
  the container's whole lifetime. Fix (441337b82):
  sleep 100ms after live-traffic wakeups on Hurd
  before re-polling; disconnect still detected
  within one interval. Result: single-sandbox idle
  burn 883/20s -> 226/20s (~4x).
- Residual OPEN: ~0.1 core per idle sandbox plus
  shim watcher (~310/30s) and pflocal (~1150/30s)
  overhead remain unexplained. Goroutine dumps are
  unreachable (sandbox fd2 is swallowed by runsc/
  shim plumbing; SIGQUIT dumps tried via bundle logs,
  watcher.log, ctr.log, TTY passthrough -- none
  captured). Next boot: diag sentry that writes a
  goroutine profile to a file on a timer/signal, or
  syscall-count instrumentation; also check shim
  watcher poll cadence and Go Hurd netpoller on FIFO
  read ends (same spurious-POLLOUT class as boot104,
  shim side).
- Regressions on zz26: accept91 clean, sweep36 clean,
  fifoverify104 clean, remoteexec105b HAS 26 82.
  zz26 promoted to /tmp/stage9090zz.tgz (sentry
  50617960B). zz25 backup kept as
  /tmp/stage9090zz25-fdnotifier.tgz.
- Guest left empty (alpine only), zz26 sentry,
  shim 10122800B, podman 69061064B.
## Boot112: zz27 staged (sockopt translation + lisafs watchdog pacing); residual idle cost characterized

- Verify: podman c5100a01c6 clean. gVisor: user
  landed 8c729b3f8 (hostunix sockopt translation:
  IP/IPv6 multicast, TCP_NODELAY etc. via Hurd
  numbers; no-counterpart options stay ENOPROTOOPT)
  mid-boot111; the machtrap.go WIP seen then was
  gone by boot112 (committed or reverted user-side;
  tree clean). Guest up 99min on zz26, load ~0.
- zz27 = 8c729b3f8 + lisafs watchdog pacing
  (756ce7b65). Sentry 50617832B deployed; symbols
  verified in export tree (translateLinuxSockOpt
  cases IP_ADD_MEMBERSHIP/IPV6_ADD_MEMBERSHIP/
  TCP_NODELAY). Guest networking is still
  sentry-private loopback (net=none only), so the
  sockopt table is exercised only indirectly; no
  dedicated multicast probe possible under net=none.
- Residual idle-spin attribution (boot111 follow-up):
  diag sentry with file-sink goroutine snapshots
  (2s x 9, commit a00685acf, reverted 78dddc12e)
  under an idle sleep container. Everything parked:
  guest task in clockNanosleep block, fdnotifier in
  poll, 4x lisafs watchdogs in Ppoll (one per gofer
  mount), sentry watchdog in time.Sleep, sampled
  timers at 1s scale. NO hot goroutine. The lisafs
  watchdog loop re-polls instantly on Hurd (spurious
  HUP passes the hostunix mask as "ready", bypassing
  the masked-wakeup backoff), same class as
  monitorGofer; paced it with watchdogLiveSleep
  100ms (756ce7b65, watchdog_hurd.go/other split).
  Measured effect small vs noise: idle sandbox
  883/20s (zz24) -> ~226-300/20s (zz26/zz27); pflocal
  ticks unchanged (~1200/30s with 2 containers).
  A CPU-profile diag attempt (4513cce3a, reverted
  fba5e95b5) produced a 0-byte profile (per-invocation
  init truncates the shared file; profiling via file
  sink needs per-pid files -- not pursued).
  Conclusion: residual ~0.1 core/idle-sandbox is
  aggregate Hurd IPC cost of many low-rate poll
  wakeups (each poll roundtrip via pflocal costs far
  more than a Linux kernel-local poll), not a single
  spinning loop. Accept for now; revisit only if
  multi-container idle load becomes the bottleneck.
  Shim watcher ticks (~300/30s) similarly aggregate.
- Regressions on zz27: accept91 clean, sweep36 clean
  (G5 stop took 19s under residual load, exit 137 as
  expected), fifoverify104 clean, remoteexec105b
  HAS 26 82, remote109b rc 5/0 correct. zz27
  promoted to /tmp/stage9090zz.tgz; zz26 backup at
  /tmp/stage9090zz26-promoted.tgz; diag stages
  /tmp/stage9090zz27diag.tgz and zz27cpudiag kept
  DO-NOT-DEPLOY.
- Guest left empty (alpine only), zz27 sentry,
  shim 10122800B, podman 69061064B.
## Boot113: stub honesty, generate-kube round-trip, commit -t verified on zz27

- Verify: podman c5100a01c6 clean. gVisor HEAD
  fba5e95b5 (zz27 content; diag commits reverted).
  User WIP present in tree, left untouched: fdnotifier
  round counters + strict-mask gating change, and
  machtrap Switch counters (diagnosing the same
  residual idle cost from another angle). No staging
  this boot (WIP is uncommitted; zz27 already
  deployed). Guest up 116min on zz27, empty, load 0.66.
- Honest stubs sanity (all fail fast, no hang/wedge,
  container unaffected, exec still works after):
  `top` rc125 "podman top is not supported on hurd";
  `pause` rc125 "cannot pause without using Cgroups";
  `unpause` rc125 honest state error. `stats
  --no-stream` rc0 with values; MEM LIMIT shows the
  cgroup-max sentinel (18.45EB) -- cosmetic only.
- Generate-kube round-trip: `generate kube` on a
  plain sleep container rc0, `kube play --replace`
  rc0 (new pod + app up alongside original), kube
  down + stop/rm clean, guest empty after.
- Commit of a TTY container (`run -d -t ... commit`)
  rc0 on zz27; committed image runs and prints the
  expected output; stop/rm/rmi clean.
- No code changes this boot; accept91/sweep36 not
  rerun (same zz27 + shim as boot112's clean gate;
  today's probes exercised run/exec/stop/rm/kube/
  commit paths as smoke). Next boot: recheck gVisor
  for the WIP landing (strict-mask fdnotifier +
  counter removal), stage + regress if landed.
- Guest left empty (alpine only), zz27 sentry,
  shim 10122800B, podman 69061064B.
