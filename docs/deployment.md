# Requirements and deployment

## Requirements

- Linux with Go 1.26.8 or newer to build (no CGO).
- `ecapture` v2 or compatible binary available as `ecapture` (or configured via
  `ecapture_bin`) with pcapng text-source support and `--text-raw` output:
  `ecapture <module> --model text --text-source pcapng --text-raw`.
  The `tls`, `gotls`, and `gnutls` modules are supported for v1.
- Capture privileges: run `capture` or `tui` as root, or grant the service
  `CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN` (kernel 5.8+).
- Built-in probes for Claude Code, OpenCode and Codex: x86-64 and Linux 5.17 or
  newer. Elsewhere the rest works without them.
- Traffic audit collector: Linux kernel 5.8+ with readable kernel BTF at
  `/sys/kernel/btf/vmlinux` (CO-RE eBPF, loaded in-process). Containers are
  not treated specially. `capture --mode
  traffic` and `tui --mode all|traffic` need
  these; `doctor` verifies them as required `kernel` and `btf` checks.
  `capture --mode inference` and `tui --mode inference` run only the request
  probes: eCapture and the built-in ones, which also need BTF.

## systemd service

The ready-to-adapt unit in [`examples/aicapture.service`](../examples/aicapture.service)
runs as the unprivileged `aicapture` user with ambient capabilities and an
explicit `--config /etc/aicapture/config.toml` path.
`ConfigurationDirectory=aicapture` creates `/etc/aicapture` before startup, and
`aicapture` honors the resulting `CONFIGURATION_DIRECTORY` variable for
non-root config defaults.

Under systemd, `capture`'s default JSONL sink writes one JSON object per line
to stdout (collected by journald), while diagnostics and warnings go to stderr.
The unit sets `LimitMEMLOCK=infinity` for the eBPF flow collector and runs
`aicapture doctor` as `ExecStartPre` so missing kernel 5.8+/BTF support is
caught before startup. Use `capture --mode traffic` to stream the traffic audit
JSONL sink, or run `aicapture tui` interactively for live inference and
traffic views.

To run as root instead, remove `User=`, `Group=`, and `AmbientCapabilities=` from
the unit and point `--config` at the root default
(`/etc/aicapture/config.toml`).

## Ambient capabilities (non-root)

To run as a dedicated unprivileged `aicapture` user, grant capabilities on the
systemd unit:

```ini
AmbientCapabilities=CAP_BPF CAP_PERFMON CAP_SYS_PTRACE CAP_NET_ADMIN
```

Ambient capabilities are inherited by child `ecapture` processes. Setting file
capabilities only on the `aicapture` binary with `setcap` is not supported
because the spawned `ecapture` binary would not inherit them.

## Checking with `aicapture doctor`

```bash
aicapture doctor --config /etc/aicapture/config.toml
aicapture doctor --config /etc/aicapture/config.toml --langfuse-host https://cloud.langfuse.com
```

`--langfuse-host` overrides the Langfuse host for the `langfuse` sink check.
Checks config validity, capabilities (root is OK), kernel release (`kernel`
required check: major.minor 5.8 or newer for the flow collector), kernel BTF at
`/sys/kernel/btf/vmlinux` (`btf` required check), `ecapture tls --help` for
`--text-raw`/`--text-source`, resolved `gotls` binaries and configured profile
`gotls` entries, profile executable lookups, and the configured capture
interface when set. Per-sink checks depend on `sink`: `langfuse` performs a
required check of the host and `LANGFUSE_PUBLIC_KEY`/`LANGFUSE_SECRET_KEY`
(never printing key values); `json` emits a required `sink` check that
output goes to stdout with no storage. It exits non-zero when a required check
fails. Missing `gotls` paths and missing profile executables are optional
failures without failing the exit status.
