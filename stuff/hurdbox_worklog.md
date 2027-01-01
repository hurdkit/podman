# Hurdbox Podman/GVisor Hurd cell — implementation worklog

Date: 2026-12-30. Scope: Phase 0 spikes and Phase 1 Podman/gVisor wiring
from `stuff/hurdbox_plan.md`, executed on a hurdkit `hurd.vm.qcow2` VM with
the local Go/Hurd toolchain. Phase 2/3 Hurdbox backend work was implemented
afterwards on the Hurdbox `podman-cell` branch; follow-up sibling fixes and
implementation notes are recorded below.

Branches:
- `venatiodecorus/podman` branch `hurdbox-cell` (base `hurd` + plan commit)
- `venatiodecorus/gvisor` branch `hurdbox-cell` (base `hurd`)

Toolchain used locally:
- Hurd Go port: `/home/tony/dev/irc/hurdkit-go` (`GOOS=hurd`, `GOARCH=amd64`)
- cross gcc: `/home/tony/opt/x86_64-gnu/bin/x86_64-gnu-gcc`
- gVisor export/stage: `HURD_REF=hurdbox-cell bash sync-go-export-hurd.sh`

## Results by gate

### P0.1 — build and stage (PASS)
- Podman build script `hack/hurd-build.sh` committed in the Podman branch
  produces `podman` (~68.6 MB), `conmon-hurd` (~9.6 MB), and
  `stuff/catatonit/catatonit` (2528 B).
- gVisor `sync-go-export-hurd.sh` produces a 37 MB stage tarball containing
  `runsc` (~21.9 MB), `gvisor-bin/gvisor_sentry` (~50.1 MB), and
  `gvisor-bin/gvisor-sentry-prewarmer`.
- Fresh `hurd.vm.qcow2` VM install: extract stage under `/usr/local/bin`,
  install `conmon-hurd` at `/usr/local/libexec/podman/conmon`, catatonit at
  both `/usr/local/libexec/podman` and `/usr/libexec/podman`, podman at
  `/usr/local/bin/podman`; `/etc/containers/storage.conf` with
  `driver="vfs"`, graphroot `/run/podman-storage`, runroot
  `/run/podman-runroot`; `/etc/containers/policy.json` with
  `insecureAcceptAnything`.
- Fresh-VM evidence: `podman version` reports `OS/Arch: hurd/amd64`,
  `podman info` discovers conmon-hurd and runsc/machtrap, `podman pull
  --platform linux/amd64 docker.io/library/alpine:latest` succeeds, and
  `podman run --rm --network=none alpine /bin/echo FRESH_HELLO` prints
  `FRESH_HELLO` rc=0.

### P0.2 — workspace bind through Hurd 9pfs (PASS)
- Host `9p-server.py` workspace + Hurd `settrans -ca <same-path> /hurd/9pfs
  10.0.2.2:<port>` + `podman run -v <same-path>:<same-path>:rw`.
- Verified: container reads/writes host files through 9pfs; path containing a
  space works; read-only bind returns EROFS on write; missing host source
  fails loudly (`mounting submounts ... errno 2`, rc=126); workspace under
  `/tmp` works; sibling host sentinel is not visible; symlink within
  workspace resolves, symlink to an outside path is not followed/visible.
- Note: early 9pfs binds appeared as an empty directory due to the
  `O_NOFOLLOW` translator bug below, not mount ordering; after the fix both
  normal and `/tmp` workspace paths work.

### P0.3 — host networking / proxy reachability (PASS)
- Standalone `runsc --network=host` and Podman `--network=host` work on
  Hurd: container reaches host services on `10.0.2.2:<port>` through Hurd
  pfinet.
- Podman wiring (commit `0a0b49a556`): Hurd `sharedConmonArgs` adds
  `--runtime-arg --network=host` when the container's network mode is
  `host`; no manual `--runtime-flag` is needed. Default/no-network containers
  do not get hostinet.
- Restricted QEMU VM (`restrict=on`, `ipv6=off`, only
  `guestfwd=tcp:10.0.2.2:18082-cmd:<relay proxy>`), with a container using
  `--network=host`:
  - forwarded proxy request returned 200 `{"id": "fixture-model", ...}`
    (credproxy forwarded to fake provider and injected the secret);
  - direct host fixture on unforwarded port 18081 was refused (`Connection
    refused` / `DIRECT_BLOCKED`);
  - `--network=none` to the forwarded port was `Network unreachable`
    (`NONE_BLOCKED`).
- Podman default `podman run ...` without `--network` still fails loudly
  with `networking is not supported on hurd (net=none only)` because specgen
  defaults to bridge; a cell must pass `--network=host` or `--network=none`.

### P0.4 — Linux agent in container (PASS)
- glibc Linux image `node:22-bookworm-slim` runs (node v22.24.0 under
  machtrap), and smaller `node:22-alpine` (musl) runs too.
- Pi 1.5.0 bundle runs in `node:22-alpine` with
  `/opt/hurdbox/agents/pi/modules` and workspace bind-mounted at same path.
  Through host credproxy + `tests/fake_provider.py`, Pi returned
  `PI_RESPONSE_OK` (3 POST `/v1/chat/completions`, all `ALLOW ... cred=yes`
  in proxy audit), wrote `agent-edit.txt` (`from-pi`) on the host workspace
  via 9pfs, injected `Bearer fixture-provider-token-only` in place of the
  dummy key, and did not expose the outside sentinel in provider traffic.
- Linux Crush `/usr/bin/crush` is glibc dynamically linked; in
  `node:22-alpine` it runs after `apk add --no-cache gcompat`
  (`crush version v1.1.0`). A prebuilt cell agent image must include
  `gcompat` (or use a glibc base image).

### Phase 1 — fresh-VM repeat and cell container lifecycle (PASS)
- Rebuilt both branches from committed trees using the committed scripts:
  `hack/hurd-build.sh` and `HURD_REF=hurdbox-cell sync-go-export-hurd.sh`;
  installed on a fresh VM; `podman pull --platform linux/amd64 alpine`,
  `podman run --network=none ... echo` rc=0, and `--network=host` fetch from
  `10.0.2.2:18080` returned `HOSTINET-OK` with no extra runtime flag.
- Long-lived cell lifecycle: `podman run -d --name cell --init
  --network=host alpine ... sleep`, `podman exec cell ...` rc=0, `podman
  stop cell` rc=0, `podman rm -f cell` rc=0, `podman ps -a` empty; disk free
  recovered to ~1.3 GB after removal.

## Issues encountered and fixes

1. **gVisor export build drifted / missing Hurd x/sys (fixed in gVisor).**
   - A fresh clone's `sync-go-export-hurd.sh` checked out floating
     `origin/go` HEAD (2026-12-30), which pulled unrelated upstream API drift
     (new passt/netip code, mseal, etc.) and x/sys v0.50 lacking Hurd
     `Winsize`/`Termios`; `go build ./runsc` failed.
   - Root cause: the original worktree had been pinned to the synthetic go
     export commit for branch base `3cfd83e7a` (`499248496`); the script did
     not pin it, and upstream x/sys has no Hurd generated types.
   - Fix: `sync-go-export-hurd.sh` now defaults `GO_EXPORT_REF` to the go
     branch commit at the Hurd branch's merge-base and checks out/refreshes
     the export worktree there; overlays
     `tools/hurd-xsys/unix/{syscall_hurd_shim.go,types_hurd.go}` into an
     x/sys copy and adds `go mod edit -replace golang.org/x/sys=...`.
     Also honors `GOROOT`, `GVISOR`, `CC`, `HURD_REF` instead of hardcoded
     paths. Commits `4d677b65a`, `ed7b5b22f`.
   - Residual: `tools/hurd-xsys` is a copied shim; proper fix is Hurd x/sys
     support upstream. Re-syncing to a newer master later will require
     rebasing the Hurd branch and may surface new drift (e.g. the mseal
     file was only hit when the float was tested).
   - Review follow-up: the export worktree now runs `git clean -fdxq` on
     checkout so re-syncing with a different `HURD_REF` or rebased export
     cannot leave stale untracked Hurd files; verified with a planted stale
     file removed on the second run.

2. **conmon-hurd missing `/run/libpod/attach` on fresh installs (fixed in Podman).**
   - `doCreate` bound `/run/libpod/attach/<id>` before any mkdir; watcher and
     exec paths already created it, so long-lived guests masked the problem.
     On a fresh VM create failed `bind: no such file or directory`, rc=126.
   - Fix commit `e0138260c7`: create the attach directory before parent
     listen and report errors on the sync pipe.

3. **Hurd `O_NOFOLLOW` returns the untranslated mountpoint node (fixed in gVisor).**
   - Gofer opens mount sources with `O_NOFOLLOW`; on Hurd a translator
     mountpoint opened with `O_NOFOLLOW`/glibc's O_NOTRANS lookup returns the
     underlying ext2fs directory (stat inode 130537, uid root) instead of the
     9pfs translator (inode 19590650, uid nobody). The gofer's `Getdents64`
     reopened by path without NOFOLLOW and saw the file, while `Walk` used
     the underlying fd and failed ENOENT. Hurd's glibc nofollow check permits
     root-owned translators but leaves the result untranslated.
   - Fix commit `68aec9068`: Hurd `hostunix.Open`/`Openat` translate
     `O_NOFOLLOW` to Hurd `O_NOLINK` (0x40), which follows translators and
     returns the symlink node itself; then `Fstat` the fd and return
     `ELOOP` for the symlink node, preserving atomic no-follow rejection.
     Verified 9pfs binds, `/tmp` binds, symlinks inside workspace, and outside
     symlink containment. Review follow-up: an intermediate-symlink probe on
     Hurd (`/tmp/alias/file` where `alias` is a symlink) succeeded with both
     `O_NOLINK` and `O_NOFOLLOW`, matching Linux final-component semantics;
     no regression found.

4. **Hurd pfinet rejects TCP keepalive timers; Node/libuv fails to connect (fixed in gVisor).**
   - `node fetch` failed `connect ENOPROTOOPT 10.0.2.2:...`; runsc strace
     showed `socket` and `TCP_NODELAY`/`SO_KEEPALIVE` succeed, then
     `setsockopt(SOL_TCP, TCP_KEEPIDLE, 60) = -1 errno=92 (ENOPROTOOPT)`.
     Linux accepts this; libuv treats the setsockopt failure as connection
     error.
   - Fix commit `375d7d0bc`: hostinet `SetSockOpt` treats `ENOPROTOOPT` on
     Hurd for `TCP_KEEPIDLE`/`TCP_KEEPINTVL`/`TCP_KEEPCNT` as a no-op.
     Node fetch and Pi then worked end-to-end. Keepalive timers are not
     actually enforced on Hurd (acceptable v1; document).

5. **3 GB VM root disk can fill from vfs image + failed container clones.**
   - `node:22-bookworm-slim` plus a few failed-start vfs clones filled root
     to 98%; subsequent containers failed at `StartRoot` EOF/exit 128.
     `podman system reset -f` + smaller `node:22-alpine` restored ~0.5 GB;
     clean VM root before testing and avoid failed starts accumulating.
   - Residual/requirement: vfs storage + preloaded agent image needs disk
     headroom; failed starts can leave `vfs/dir/<id>` clones not tracked by
     `podman ps -a`. For cells, use the aux disk or reset a throwaway VM;
     Hurdbox deploy should stage minimal images and verify free space.

6. **Default Podman network mode is bridge (fails on Hurd).**
   - `podman run` without `--network` fails `networking is not supported on
     hurd (net=none only)`; explicit `--network=none` is loopback-only and
     explicit `--network=host` uses hostinet (fixed above). Hurdbox cell
     commands should pass one explicitly.

7. **gVisor per-spec flag annotation is not enabled.**
   - `--annotation dev.gvisor.flag.network=host` failed create because
     `--allow-flag-override` is off by default; not used. Podman's per-container
     host-mode runtime arg is the supported path.

8. **Platform mismatch warning is benign.**
   - Pulling `linux/amd64` images on `hurd/amd64` prints a platform warning;
     pulls need explicit `--platform linux/amd64`. Images run correctly under
     the Sentry Linux ABI.

9. **Crush glibc dependency in Alpine.**
   - `/usr/bin/crush` requires glibc; `node:22-alpine` needs `gcompat` (via
     apk during image build) or a glibc base image. Pi/Node is musl-native.

10. **Hurd x/sys SCM_RIGHTS parser offset mismatch (fixed in both forks).**
    - The shim encoded `UnixRights` data at `CMSG_ALIGN(sizeof(cmsghdr))`
      = offset 16 (matching Hurd glibc `CMSG_DATA`), but
      `ParseSocketControlMessage` copied data from offset 12, so
      `UnixRights(7,9)` decoded garbage fds and wrong length.
    - Fixed parser to use the aligned 16-byte offset and reject messages
      shorter than that. Round-trip now prints `fds [7 9] err <nil>` on
      Hurd. Fixed in `gvisor/tools/hurd-xsys/unix/syscall_hurd_shim.go` and
      `podman/vendor/golang.org/x/sys/unix/syscall_hurd_shim.go`.

11. **Hurd 9pfs buffers writes per open fd; gVisor gofer kept host fds open (fixed in gVisor).**
    - `echo > /workspace/file` and Node writes were invisible on the host until
      unmount; native Hurd probes showed 9pfs flushes a host fd's buffered
      writes on close/fsync, while gVisor's lisafs `Flush` was unsupported and
      no-op and the gofer retained the open host fd. Fixed in `runsc/gofer/fs/lisafs.go`
      (`hurdbox-cell`): Hurd advertises lisafs `Flush` and `openFDLisa.Flush`
      best-effort fsyncs the host fd. Verified shell and Node writes appear on
      the host immediately after application close.

12. **Hurd 9pfs `fsync` flushes but returns `EIO` (handled in gVisor).**
    - Native Hurd `fsync`/`fdatasync` on 9pfs returns EIO after flushing data;
      ext2fs succeeds. Node `fs.fsyncSync`, SQLite migrations, and other apps
      treat that as an I/O error. `openFDLisa.Sync` on Hurd now ignores EIO
      (post-flush) and returns success. Node built-in SQLite and Linux Crush
      migrations then pass.

13. **gVisor `pwritev2` rejected `RWF_NOAPPEND` (fixed in gVisor).**
    - Node 22 on musl implements positional `fs.writeSync(fd, ..., pos)` through
      `pwritev2(fd, iov, cnt, offset, RWF_NOAPPEND)`. gVisor accepted only
      `RWF_HIPRI` and rejected the `0x20` flag, breaking Node SQLite and Linux
      Crush. Added `linux.RWF_NOAPPEND`, honored it in gofer/tmpfs/vfs write
      paths (per-IO suppression of `O_APPEND`), and verified Node SQLite in
      tmpfs and 9pfs.

14. **Podman Hurd left a stale default seccomp allowlist (fixed in Podman).**
    - `generate.New("linux")` seeds the OCI spec with the generic runtime-tools
      seccomp profile, which omits `preadv2`/`pwritev2`; `security_hurd.go` did
      not clear or replace it. gVisor enforced the profile and returned EPERM on
      `pwritev2`, breaking SQLite/Node writes. `securityConfigureGenerator` on
      Hurd now clears `g.Config.Linux.Seccomp` (no libseccomp/Hurd host seccomp;
      machtrap is the boundary). OCI config verified `seccomp: None`.
    - Follow-up (issue #1): Hurd threat model documented in
      `stuff/hurd_plan.md` §3.5 (seccomp-unconfined; VM + gVisor/machtrap is
      the boundary); `DefaultSeccompPath()` returns empty on Hurd; explicit
      profile paths, inline profiles, and `--seccomp-policy image` now fail at
      spec generation, while `seccomp=unconfined` remains accepted.
      Regression test `pkg/specgen/generate/security_hurd_test.go` covers the
      OCI config (no stale allowlist blocking `preadv2`/`pwritev2`) and seccomp
      flag handling.

15. **Same-path workspace under `/tmp` disabled gVisor's internal `/tmp` tmpfs.**
    - runsc only mounts an internal tmpfs over `/tmp` when `/tmp` is empty; a
      bind mount for a workspace under `/tmp/...` made it non-empty, leaving
      `/tmp` on 9pfs where writable shared mmap fails `ENODEV` (SQLite WAL
      `-shm` -> `SQLITE_IOERR_SHMOPEN`). Hurdbox `sandbox-podman.sh` now passes
      explicit `--tmpfs /tmp` (skipped only when `/tmp` is the workspace
      mountpoint); verified `/tmp` tmpfs + nested workspace bind.

16. **Podman Hurd cell limits: unsupported options now fail early; feature matrix documented (issue #2, fixed in Podman/Hurdbox).**
    - Decision: Hurdbox v1 Podman cell contract is one rootful container per
      disposable Hurd VM with `vfs` storage; resource limits, port publishing,
      checkpoint/restore, rootless/non-vfs storage, and full supervision parity
      are out of scope for v1 (VM/QEMU is the isolation/resource boundary, with
      `CPU_NUM`/`RAM_MB`/aux disk controls). Feature matrix and rootful/vfs
      requirement documented in Hurdbox README/PLAN and `stuff/hurd_plan.md`
      §3.6.
    - Podman Hurd now rejects port publishing (`-p`/`-P`), non-disabled
      cgroups/cgroup parent, resource limits (container and pod), rootless
      setup, and checkpoint/restore with clear early errors. Deferred feature
      issues: `venatiodecorus/podman` #5 (cgroups/resource limits), #4
      (checkpoint/restore), #7 (port publishing/network namespaces), #6
      (rootless/non-vfs storage), #3 (stats/top/exec parity). Hurd regression
      tests cover spec validation and checkpoint/restore diagnostics.
    - Follow-up (2027-01-01): running `podman version` as a real non-root user
      exposed an initialization-order bug: the local engine tried to open
      `/run/libpod/events/events.log` before `SetupRootless` could return the
      documented error. `persistentPreRunE` now rejects non-root local Hurd
      commands before engine initialization, while `SetupRootless` remains a
      guard for direct engine callers. `cmd/podman/root_hurd_test.go` exercises
      the early guard in a dropped-credential helper process. Also added
      `libpod/container_top_hurd_test.go` for the stable `top` diagnostic.
    - Fresh-VM CLI verification against the rebuilt artifacts: non-root
      `podman version`, `-p`, `--memory`, a seccomp profile path, checkpoint,
      and `top` all fail with their documented Hurd diagnostics. Overlay on a
      fresh graphroot fails `driver not supported`; `podman stats --no-stream`
      returns live sentry CPU/memory/pid accounting. The rootful same-path
      workspace/exec/TTY/down integration gate remains green.

## Phase 2/3 implementation notes (Hurdbox `podman-cell` branch)

Implemented in the Hurdbox `podman-cell` branch using the recipe above:
- `scripts/env.sh` exports `PODMAN`/`GVISOR` and Hurd Go/cross-gcc paths;
  `scripts/deploy-podman.sh` stages committed fork artifacts and the preloaded
  image; `scripts/sandbox-podman.sh` implements up/run/enter/status/down/list
  with the shared proxy/policy/9p relay model and persisted cell backend;
  `agents.d/pi.sh`/`agents.d/crush.sh` stage Linux runtimes for Podman cells.
- Hurdbox gates passed against these branches: `test-sandbox-egress.sh`,
  `test-agent-launch.sh`, `test-agent-request.sh` (Pi + Linux Crush),
  `test-sandbox-crash.sh`, `test-sandbox-wedge.sh`, and
  `test-sandbox-podman-cli.sh` (status/list/run/TTY enter/down with persisted
  backend, path with spaces under `/tmp`).
- Residual Hurd 9pfs bug recorded in Hurdbox ancillary #50: `ftruncate` to a
  nonzero length leaves size 0 on 9pfs; agent state stays on tmpfs `/tmp`.

## Phase 2/3 handoff notes

- Hurdbox should add a Podman backend without changing the shared proxy/policy/
  9p relay/state-cleanup model:
  1. Build/stage artifacts using the two committed build scripts; stage
     `stage.tgz` under `/usr/local/bin`, conmon/catatonit paths above,
     `storage.conf`/`policy.json`; `podman load -i <prebuilt image tar>` in the
     restricted VM (no registry pulls during cell use).
  2. Boot the dedicated Hurd VM with QEMU `restrict=on`, `ipv6=off`, guestfwd
     relays for 9p and credproxy only (verified with exact restricted setup).
  3. Mount host workspace via 9pfs at the same absolute path (`settrans -ca`);
     container gets `-v <path>:<path>:rw` (or `:ro`), `--network=host` (Podman
     automatically adds runsc `--network=host`), workspace symlink/sentinel
     behavior verified.
  4. Create a long-lived cell container (`--init --network=host -v ...`) and
     run agent commands with `podman exec`; inject `HURDBOX_PROXY_URL=http://10.0.2.2:<guestfwd-port>`
     and dummy provider keys; `podman stop/rm -f` then discard VM.
  5. Linux agent images: Pi bundle + Node 22 Alpine works (Pi 1.5.0); Linux
     Crush needs gcompat in the preloaded image. Hurd `node-hurd`/`crush-hurd`
     binaries do not run inside the Sentry.
  6. Update Hurdbox tests to run egress/agent/crash/wedge against both
     backends; preload images and keep generous startup timeouts.

- Remaining known limitations: host keepalive timers ignored; vfs storage disk
  pressure; rootful only; no checkpoint/top/cgroups/port publishing; machtrap
  serialization; gVisor branch still pins the old base export until rebased.
