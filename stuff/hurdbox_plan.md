# Hurdbox + Podman/GVisor Hurd cell — integration plan

Status: Phase 0 (P0.1–P0.4), Phase 1, and the Hurdbox Phase 2/3 backend
implementation are verified (2026-12-30): sibling fixes are on the Podman and
gVisor `hurdbox-cell` branches, and the backend lives on the Hurdbox
`podman-cell` branch. See `stuff/hurdbox_worklog.md` for evidence, fixes,
issues and the implementation/handoff notes.
Scope: add a Podman container cell backend to `hurdbox` alongside the existing
subhurd cell, using the Hurd Podman port in this fork and the Hurd gVisor port
(`venatiodecorus/gvisor`, branch `hurd`). Read `stuff/hurd_plan.md` and
`stuff/resume_agent.md` first for the Podman/gVisor port's own history, known
issues, and build recipes.

## 1. Repos and branch ownership

| Role | Location | Branch | Notes |
|---|---|---|---|
| Podman Hurd port | `venatiodecorus/podman`, fork of `hurdkit/podman` | `hurd` | local engine, `conmon-hurd`, Hurd build tags, `stuff/` handoff docs |
| gVisor Hurd port | `venatiodecorus/gvisor`, fork of `hurdkit/gvisor` | `hurd` | `machtrap` platform, Hurd host/unix/hostnet/lisafs support |
| Hurdbox integration | `hurdbox` repo | working branch | CLI, sandbox orchestration, agents, tests |
| Upstream source of truth | `hurdkit/podman`, `hurdkit/gvisor` | `hurd` | keep syncable; our forks are development forks |

Keep gVisor changes in the gVisor fork and Podman changes in the Podman fork.
As with the existing Hurdkit-family discipline, vendored fixes in Podman belong
in their owning upstream repos eventually (`containers/*`, `golang.org/x/sys`,
etc.); do not treat vendored edits as a permanent merge surface.

## 2. Current port state (assume this as the baseline)

The Hurd branches are real, early-stage ports, not production code yet.

- Podman on Hurd uses local engine mode, rootful only, file locks, `vfs` storage
  (no overlay mounts), and a Go `conmon-hurd` shim in `cmd/conmon-hurd`.
- gVisor is the **only** OCI runtime for Hurd Podman (`runsc` with the
  `machtrap` platform; Linux syscalls trap through the Mach exception port).
  Do not add crun/runc support "for completeness"; there is no Linux namespace,
  cgroup, mount, ptrace, or seccomp substrate on Hurd for them.
- Verified end-to-end in the Hurd VM against `alpine`: run/exec/attach (TTY via
  legacy BSD pty + console socket), create/start/stop/rm, bind mounts (`-v`
  directory RW/RO and single files), `--tmpfs`, named volumes, pods + kube play,
  build/commit/cp, healthcheck, restart policies, `stats` (sentry-backed), and
  the `--init` nolibc `catatonit` in `stuff/catatonit/`.
- Current hard limits:
  - Networking in Podman is `net=none` only. `--network host` is accepted by
    specgen/inspect but still runs inside the Sentry's private loopback stack;
    no container-to-host or container-to-container traffic. Port publishing and
    bridge/netavark/pasta are unsupported.
  - gVisor's Hurd `hostinet` implementation exists in the gVisor branch, and
    `runsc --network=host` is accepted on Hurd, but it is not wired through
    Podman nor verified end-to-end through Hurd pfinet/QEMU networking.
  - `machtrap` serializes guest execution (`ConcurrencyCount() == 1`),
    sandbox launch is slow (tens of seconds), and idle Sentry/shim load is
    around ~0.1 host CPU per idle sandbox. Not suitable for many containers in
    one VM.
  - Only Alpine/musl Linux images have been exercised. Hurd glibc binaries do
    not run inside the Sentry (expected: the Sentry implements the Linux ABI,
    not Hurd's Mach ABI); Linux glibc images are expected to work but are
    unverified.
  - Checkpoint/restore, `podman top`, pause, cgroups, and port publishing are
    unsupported/stubbed. Some attached/startup paths have historically been
    flaky; fresh VMs and bounded probes are the established method.
  - The gVisor `hurd` branch has code and `sync-go-export-hurd.sh`, but its
    `stuff/runsc_plan.md` referenced by `stuff/hurd_plan.md` is not pushed.
- 2026-12-30 status: all Phase 0 gates (fresh staging, 9pfs workspace binds,
  restricted hostinet/credproxy reachability, Linux Pi agent) and the Phase 1
  fresh-VM/lifecycle gate passed; fixes are in the `hurdbox-cell` branches
  listed in `stuff/hurdbox_worklog.md`.

## 3. Target architecture

A Podman cell is a dedicated Hurd QEMU VM running the Podman Hurd stack; it uses
the same VM boundary and host-side policy/proxy model as a subhurd cell.

```
host Linux
  ├─ credproxy + policy/secrets (stays host-side)
  ├─ 9p server (workspace only, host user)
  └─ dedicated Hurd QEMU VM per cell (restricted user net; guestfwd relays only)
       ├─ Hurd top-level root + Podman Hurd engine
       ├─ conmon-hurd + runsc (gVisor Sentry, machtrap)
       └─ one long-lived Linux container, workspace bind-mounted
            └─ Linux ELF agent/runtime inside Sentry
```

Decisions to implement, not re-litigate without new evidence:

1. **Keep one throwaway VM per cell.** Podman Hurd is rootful and the VM root is
   writable; a shared VM is not a sufficient isolation boundary for agent work.
2. **Podman runs in the Hurd VM; no Linux guest VM.** The point of this fork is
   the Hurd port. gVisor unterminates Linux ABI for the container workload.
3. **One cell container per VM.** Keep the cell model simple and align with
   `sandbox up/run/enter/status/down`. Create it during `up` with a long-lived
   PID 1 (e.g. `--init` nolibc catatonit + a sleep/agent loop), so
   `sandbox run`/`enter` are `podman exec` and startup cost is paid once per
   cell. Bind mounts (workspace, staged agent dir) are fixed at create time;
   stage agent files in the pre-cell hook before container creation.
4. **Container rootfs is preloaded.** Cell egress is restricted, so do not pull
   images from a registry at cell startup. Build/load an agent base image tar
   during deployment or bake it into the base image; stage it into the VM and
   `podman load` before container creation.
5. **Host proxy access requires real gVisor host networking.** Preferred path:
   `runsc --network=host` via a Podman runtime/config flag, with the Sentry's
   hostinet stack using the VM's Hurd pfinet. The existing QEMU restricted
   network + `guestfwd` relays then preserve the subhurd egress model: the
   container reaches only assigned host-loopback services (proxy; workspace is
   9pfs, not container network). Do not fall back to a container bridge/NAT.

## 4. Workstreams and gates

### Phase 0 — integration spikes (time-boxed; record exact commands/results)

**P0.1 Build and stage the stack in a fresh Hurd VM.**
- Build podman, conmon-hurd, gVisor stage (`runsc`, `sentry`, prewarmer,
  `gvisor-bin`), catatonit from the forks' `hurd` branches. Use the existing
  recipes in `stuff/resume_agent.md` and `sync-go-export-hurd.sh`; adapt to this
  environment's Go Hurd toolchain and cross gcc paths.
- Install into a throwaway Hurd VM: binaries, catatonit at both
  `/usr/libexec/podman` and `/usr/local/libexec/podman`, `storage.conf` with
  vfs graphroot/runroot, `policy.json`, image loaded.
- **Gate:** on a fresh VM, `podman version`/`info` run, a preloaded Alpine
  container runs `echo`, and no manual repair is needed.

**P0.2 Workspace bind through Hurd 9pfs.**
- Reuse existing host `9p-server.py` + QEMU `guestfwd` relay; mount the
  workspace in the Hurd top-level tree with
  `settrans -ca <same-path> /hurd/9pfs 10.0.2.2:<port>`.
- Create/run a container with `-v <same-path>:<same-path>:rw`; write inside
  container, verify on host through 9p; repeat for a path containing spaces;
  test read-only bind and a missing-host-path error.
- **Gate:** container writes land on the host at the same absolute path, and
  files outside the workspace are not bind-visible. This must be verified
  specifically when the bind source sits on the 9pfs translator (the port's
  bind tests used local VM paths).

**P0.3 Host networking / proxy reachability.**
- First test `runsc --network=host` standalone on the Hurd VM: enable pfinet
  networking, map a host-forwarded TCP port (existing QEMU restricted net +
  `guestfwd`), and run a small containered client (e.g. busybox/nc) to reach
  the forwarded proxy address; verify direct egress to a separate host fixture
  is refused.
- Then wire Podman: pass `--network=host` (runtime flag/config or explicit
  conmon-hurd/runsc plumbing), run `podman run --network=host`, and verify
  `NetworkMode`/spec/inspect are honest, default remains loopback-only, bridge
  still fails loudly.
- **Gate:** container reaches the host credproxy via the forwarded address and
  cannot reach a direct host sentinel. If gVisor hostinet fails here, stop and
  design the narrow fallback (e.g. proxy Unix socket bridge) before writing
  hurdbox code; do not silently leave cells without a proxy path.

**P0.4 Linux agent inside the container.**
- Validate a Linux Node/Pi bundle (or Alpine node image + Pi JS) and a Linux
  Crush binary inside the container; verify cwd is the workspace, workspace
  edits land on host, exit status propagates, and a non-allowlisted proxy
  request/test fixture behaves as expected. Note whether the chosen binaries
  are musl/static or glibc; prefer musl/static for the first pass. Hurd
  `node-hurd`/`crush-hurd` binaries cannot run inside the Sentry.
- **Gate:** one agent invocation completes a write through the proxy into the
  workspace and tears down cleanly.

### Phase 1 — Podman/gVisor wiring (in their forks as needed)

- gVisor: make `--network=host` stable on Hurd for the P0.3 cases; fix
  hostinet/pfinet/socket/poll gaps surfaced by the spike; add/keep a native
  Hurd regression test where practical. Do not regress machtrap lifecycle,
  bind mounts, or the existing `net=none` path.
- Podman: expose and document the host-network path through Podman (no change
  to Linux behavior if a Hurd-gated config/runtime flag is enough); keep
  `net=none` as default. Verify container PID1/exec/stop/rm and storage cleanup
  on fresh VMs; keep `conmon-hurd`, catatonit, vfs storage, and rootful-only
  limits documented.
- Record known limitations and required artifacts for hurdbox (exact binary
  paths, config file contents, build commands, startup latency measurements,
  disk usage of the agent image + one container).
- **Gate:** fresh-VM repeat of P0.1–P0.4 using only committed branch artifacts,
  with no hand-copied diagnostic binaries.

### Phase 2 — Hurdbox backend abstraction and orchestration

Files to add/modify in `hurdbox`:

- `scripts/env.sh`: sibling paths for the developmental Podman/gVisor forks
  (e.g. `PODMAN`, `GVISOR`, plus Go Hurd toolchain/build paths if not already
  configured), keeping overrides via env.
- `scripts/deploy-subhurd.sh` is the existing deployment pattern; add a
  sibling `scripts/deploy-podman.sh` that builds or stages the committed
  artifacts and installs/configures them in a fresh Hurd VM, plus image load.
  Reuse `scripts/vm.sh put/run`; keep host-side proxy/policy untouched.
- Split `scripts/sandbox.sh` into shared orchestration plus a cell backend:
  - shared: proxy lifecycle, policy/secrets validation (must be outside
    workspace), 9p server + relay setup, cell state/locking, exit cleanup,
    workspace/path checks;
  - subhurd backend: current VM deploy + subhurd-add/delete/splice-SSH path;
  - podman backend: Hurd VM boot, `deploy-podman`, workspace 9pfs mount,
    container create/start, `podman exec` for `run`/`enter`, container/VM
    cleanup.
- Add cell-type selection and state recording, e.g. `HURDBOX_CELL=subhurd`
  (default) or `HURDBOX_CELL=podman`, persisted in the cell dir; `sandbox list`
  should show both and `status` should report container/VM health.
- `run`/`enter` contract: run through `podman exec` into the cell container at
  the workspace mountpoint, injecting `HURDBOX_PROXY_URL` with
  `podman exec -e`; preserve exit status and TTY flags. Stage agent binaries in
  the pre-cell hook into a VM directory bind-mounted into the container (or a
  prebuilt agent image) before container creation.
- `down`: `podman rm -f`/storage cleanup inside VM if responsive, then discard
  VM; preserve the existing postcondition checks (no VM/relay/process residue).
- Timeouts: set backend-specific wait deadlines from measured startup latency;
  keep SSH keepalive/crash/wedge behavior; one VM per cell keeps the existing
  QEMU crash/wedge cleanup model.
- **Gate:** `sandbox up/run/enter/status/down` works with each backend using
  the same CLI, and `test-sandbox-egress.sh` passes for a Podman cell
  (workspace write-back, direct host fixture blocked, proxy inject/redact/403,
  clean teardown).

### Phase 3 — agents, image, tests, docs

- Update `agents.d/pi.sh` and `agents.d/crush.sh` (and `scripts/agent.sh` if
  needed) with Linux/container-aware staging: use Linux Node/Pi and Linux
  Crush in the Podman cell; preserve the subhurd path unchanged. Keep
  transient config/data dirs outside the workspace and dummy provider keys +
  `HURDBOX_PROXY_URL` behavior.
- Preload the selected agent base image in the VM deployment (or stage/load a
  tar before cell creation); document image build/update procedure and vfs disk
  needs (including whether an aux disk is required rather than assuming the VM
  root has enough space).
- Add Podman variants/matrix to `test-sandbox-egress`, `test-agent-request`,
  `test-sandbox-crash`, and `test-sandbox-wedge`; keep existing subhurd tests
  green. Include: workspace same-path/space path, sentinel isolation, proxy
  injection/redaction, allowlist denial, direct egress denial, agent exit
  status, container cleanup, VM cleanup.
- Update `PLAN.md` architecture/phase history, `README.md`, and cell backend
  docs. Record exact build/stage recipe and known limitations.
- **Gate / definition of done:** in a scratch repo, a Podman-cell agent launch
  boots a fresh Hurd VM, mounts the workspace writable at the same path, runs
  the Linux agent in the container, makes an edit land on the host, cannot read
  a sibling host sentinel, sees dummy provider keys with host credproxy
  injection/redaction, fails requests to non-allowlisted hosts, and teardown
  leaves no container, VM, relay, listener, or process behind. Subhurd cells and
  their tests remain unchanged.

## 5. Risks and open questions

- **Host networking is the primary risk.** gVisor hostinet is implemented on
  Hurd but unproven end-to-end through Podman/QEMU. P0.3 decides whether this is
  a small wiring change or a deeper gVisor/QEMU issue; if blocked, agree on a
  narrow proxy transport before building on it.
- **Performance/load.** Machtrap serialization, sandbox launch latency, and
  idle CPU mean one container/cell and generous deadlines. Measure before
  setting test timeouts; do not hide startup latency behind a repeat loop.
- **Storage/disk.** vfs copies layers; preload only what the cell needs and
  verify VM free space/aux disk policy. The existing one-VM-at-a-time aux-disk
  constraint must not be violated silently by parallel cells.
- **Image compatibility.** Start with Alpine/musl and an agent image proven in
  P0.4; test glibc images (e.g. Debian/Ubuntu/node official) only after the
  basic cell is green, and record the result.
- **Experimental flakiness.** Fresh VM per cell is the primary mitigation;
  bounded SSH/timeout probes and cleanup verification are mandatory. Do not
  make a shared/persistent Podman VM a requirement for v1.
- **Documentation drift.** The gVisor fork lacks the referenced
  `stuff/runsc_plan.md`; keep decisions and results in this plan or the Podman
  `stuff/` handoff docs, and add a short status note when a gate passes.

## 6. Immediate next step for a fresh handoff

1. Sync/checkout the two `hurd` branches from the forks above; read
   `stuff/hurd_plan.md` and `stuff/resume_agent.md`.
2. Run P0.1 in a fresh Hurd VM and commit a concise build/stage recipe (or
   script) with artifact paths/sizes.
3. Run P0.2 and P0.3 next; P0.3 is the go/no-go for Podman host networking
   through gVisor.
4. Only after P0.1–P0.4 pass, implement the `hurdbox` cell backend and tests.
