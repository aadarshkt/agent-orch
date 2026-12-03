# Running sandboxes under gVisor

BUILD_GUIDE step 14. Linux only: Docker Desktop on macOS and Windows can't
run gVisor.

## Why

A sandbox today is a container with every capability dropped,
`no-new-privileges`, pid/memory/CPU limits and no network unless asked for.
All of that still runs on the host's kernel: the agent's process makes real
system calls into the same kernel that every other tenant's sandbox, the
runner, and the host share. One kernel bug reachable from a container is a
way out of every sandbox on the host at once.

gVisor puts a user-space kernel (the Sentry) between the agent and the host.
The agent's system calls are handled by the Sentry, which itself uses a
small, filtered set of host system calls. A kernel bug reached through the
agent now has to be a gVisor bug, and then a second bug reachable through
that narrow interface. That's why it's required when different tenants'
code shares a host, and optional when a host runs one tenant's trials.

The cost: system-call-heavy work (lots of small file operations, process
spawning, builds) runs slower, often 10-30%, sometimes more for I/O-bound
test suites. Measure it on your own tasks: trial startup and agent time
are recorded in each trial's `timings` note.

## Install `runsc` and register it with Docker

On the runner host (Debian/Ubuntu):

```bash
curl -fsSL https://gvisor.dev/archive.key \
  | sudo gpg --dearmor -o /usr/share/keyrings/gvisor-archive-keyring.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/gvisor-archive-keyring.gpg] \
https://storage.googleapis.com/gvisor/releases release main" \
  | sudo tee /etc/apt/sources.list.d/gvisor.list
sudo apt-get update && sudo apt-get install -y runsc

sudo runsc install          # adds the runsc runtime to /etc/docker/daemon.json
sudo systemctl reload docker
```

Check it:

```bash
docker run --rm --runtime=runsc alpine dmesg | head -3
```

gVisor's own boot messages (not the host kernel's) mean it works.

## Use it

Per experiment, in the YAML:

```yaml
sandbox:
  network: none
  oci_runtime: runsc
```

Or for every trial on a runner, whatever experiments ask for (what a
shared host should do: the operator picks the isolation, not the tenant):

```bash
SANDBOX_OCI_RUNTIME=runsc go run ./cmd/runner
```

Then run the hello experiment and check that a trial's container really ran
under gVisor while it was up:

```bash
go run ./cmd/orch run examples/hello/experiment.yaml --follow
docker inspect --format '{{.HostConfig.Runtime}}' <container>   # runsc
```

The `gateway-only` network (step 8) works unchanged: gVisor has its own
network stack (netstack) but joins Docker networks like any other runtime.

## What it doesn't change

- The runner still talks to the Docker daemon as root; gVisor protects the
  host from the agent, not from the runner.
- Sandboxes on the shared `gateway-only` network can still reach each
  other (see `backend/scripts/gateway-network.sh`).
- Resource limits are still Docker's cgroup limits, applied outside gVisor.
