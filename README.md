# o9s

> [!WARNING]
> **This project is vibe coded and has not been tested in production.** It was written with an AI
> assistant and tested against an in-memory fake OpenStack plus read-only checks on a real cloud.
> Use `--readonly` (deletes become dry runs) until you trust it, and double-check plans before confirming them.

A terminal UI for OpenStack that puts **resource dependencies** first: move from a load balancer to
its amphorae to their VMs to their ports – and back. It answers *what is this?* (find any IP or ID),
*what is it connected to?* (relations, in both directions), *what is left over?* (orphans,
deleted Kubernetes clusters) and *where do the services disagree?* (Cinder vs Nova, stuck states) –
and lets you act on it: dependency-aware deletes that show every cleanup step first.

```
 COMPUTE              │  Load balancers  3                          ╭─ web-lb ──────────────────────╮
  Servers          4  │                                             │  ACTIVE   lb                  │
                      │     NAME        VIP         PROVISIONING    │ Listeners  1                  │
 NETWORK              │   ● broken-lb   10.0.0.40    ERROR          │   ● http-80                   │
  Networks         3  │   ● kube_ser…   10.250.0.10  ACTIVE         │ Amphorae  2                   │
  Floating IPs     4  │ ▌ ● web-lb      10.0.0.30    ACTIVE         │ ▌ ● 9cee7f7f…   → go to       │
                      │                                             │   ● 2036f6ce…                 │
 LOAD BALANCING       │                                             │ Floating IPs  1               │
  Load balancers   3 ●│                                             │   ● 203.0.113.30              │
  Amphorae         3  │                                             ╰───────────────────────────────╯
```

## Install & run

```sh
go install github.com/Wieneo/o9s/cmd/o9s@latest   # or: go build -o bin/o9s ./cmd/o9s

source my-project-openrc.sh && o9s     # OS_* variables (Horizon openrc)
o9s --cloud prod                       # clouds.yaml entry (or OS_CLOUD)
o9s --demo                             # built-in fake cloud, no credentials needed
```

Flags: `--cloud`/`--os-cloud`, `--region`, `--refresh 15s`, `--readonly`, `--demo`, `--version`.

Credentials use the same sources as `python-openstackclient`: `clouds.yaml`/`secure.yaml`
(`OS_CLIENT_CONFIG_FILE`, `./`, `~/.config/openstack/`, `/etc/openstack/`) or `OS_*` variables,
including `OS_USER_DOMAIN_*`/`OS_PROJECT_DOMAIN_*` and application credentials.

## How it works

Three columns you move through from left to right – **kinds → resources → relations** – like
Finder's column view. `→` always goes one step deeper, `←` one step back. The highlighted row is
where you are; a dimmer one marks whose relations you are looking at. After jumps, a line above the
columns shows the whole path (`depth 3  server web-1 › volume data-1 › snapshot …`).

- **Sidebar** – the kinds you browse most, grouped by service, with counts and a dot when something
  needs attention (`Load balancers 3 ●`). Everything else is one `:` jump away and appears under
  *More*.
- **List** – the resources of the selected kind. Columns that say the same for every row are hidden;
  status shows as a dot and a pill. A `›` marks rows with relations.
- **Relations** – `→` loads what the selected resource is connected to (never while you scroll).
  `→` on a related resource **jumps** there: its kind is selected, its row too, and its relations
  open – so LB → amphora → VM → port is just `→ → →`. `esc` returns along the way you came.
  Resources that are not in their list (an amphora VM lives in the Octavia service project, pool
  members have no list) get a temporary list under *More*. Expensive reverse lookups (pool members
  pointing at a server) show `→ search` and load on request.
- **No circles** – relations are a graph (a router has subnets, a subnet has routers). The resource
  you came from stays visible, marked `↩ back`, and `→` on it – or on anything else on your path –
  goes back there instead of adding depth. Selecting another resource or kind yourself collapses
  the path. In the full tree (`t`), resources that already appear higher up a branch are shown as
  `↩ above` and don't expand again.

The bottom line shows the keys for what you have selected – `L`/`H` for a server, `s` for a load
balancer, `a`/`ctrl+d` only when there are actions or the resource can be deleted, the bulk keys
when rows are marked – and `?` lists the rest.

| Key | |
|---|---|
| `↑` `↓` · `pgup` `pgdn` · `g` `G` | move |
| `→` / `enter` · `←` | deeper (open, relations, go to) · one column back |
| `esc` | back to where the last jump came from (or clear the filter) |
| `/` · `S` | filter the list · sort it by a column (again: reverse) |
| `:` / `ctrl+k` | go to any kind, or **find** an IP, UUID, MAC or text across everything |
| `p` | search projects and switch to one |
| `a` | actions for the selected (or marked) resources, also on a highlighted relation |
| `ctrl+d` | delete – shows the plan first |
| `space` · `ctrl+a` | mark · mark all (bulk actions and deletes; `esc` clears) |
| `s` · `L` · `H` | load balancer health tree · server console (tail) · server history |
| `t` · `d` · `c` | full relations tree · describe (YAML, `/` searches, `n`/`N`) · copy ID, name, addresses or YAML |
| `y` · `n` | in dialogs: confirm · cancel (`enter` confirms harmless actions only) |
| `!` · `x` | messages (with the API's whole answer and the request ID) · dismiss an error |
| `r` · `?` · `q` | refresh · all keys · quit |

## Features

- **Find** – an IP finds ports and what is plugged into them, floating IPs (both sides), LB VIPs,
  amphora IPs, router gateways and the containing subnets; a UUID is looked up in every service;
  a MAC finds the port; any other text searches names and columns of all resources.
- **Orphans** (sidebar, *Health*) – unattached floating IPs and volumes, ports without (existing)
  devices, unused security groups, routers without interfaces, LBs in ERROR or stuck in PENDING,
  servers and amphorae in ERROR, amphorae whose VM is gone, volumes and snapshots stuck in a
  transitional state, attachments to deleted servers, Nova and Cinder disagreeing about an
  attachment, and resources of Kubernetes clusters that no longer exist.
- **Server history** – `H` lists Nova's instance actions, newest first: who created, rebooted,
  migrated, resized or deleted a server and when, failed attempts in red; `enter` shows the steps
  nova-compute ran (with hosts and the exception for admins). Works for deleted servers too – `H` on
  an amphora's dangling instance answers *who deleted it?*
- **Console** – `L` tails the server's console output (kernel, systemd, cloud-init, login prompt;
  the last 2000 lines) every 3 seconds. Scrolling up or `f` pauses and counts new lines; `G` or `f`
  follows again.
- **Consistency** (sidebar, *Health*) – where services disagree, each with a suggested fix:
  - Cinder says a volume is attached to a server whose Nova record doesn't have it (→ force detach),
    or to a server that no longer exists (→ reset state);
  - Nova lists a volume Cinder considers available or unattached (→ `openstack server remove volume`);
  - volumes in-use without attachments, available with attachments, stuck in `reserved`,
    `attaching`, `detaching`, … (→ the state to reset to, based on what Nova says);
  - servers stuck in a task state, or whose status disagrees with the hypervisor's power state;
  - load balancers (admin) that are ACTIVE without amphorae or miss half of an active/standby pair.

  Operations in progress are not reported: a resource must be unchanged for a few minutes, and
  volume checks wait while the server has a task running. Findings are the real resources, so the
  fix is one `a` away.
- **Cheap scans** – *Orphans*, *Consistency* and *Clusters* look at many kinds. They run once at
  startup, after the sidebar's lists have loaded, and reuse those lists (lists from the last two
  minutes are reused, concurrent requests shared) – so they add hardly any requests. They are not
  on the refresh timer: `r` runs one again, and `r` and every action always fetch fresh lists.
- **Actions** – `a` lists what applies to the selection: start/stop/reboot, LB/amphora failover,
  floating IP disassociation, image protection, and for volumes *set* (name, size, type, bootable,
  read-only – a quick pick of what to change, then just that field), *reset state*, *force detach*
  and *force delete*. *Reset state* is a quick pick too: it
  shows what Cinder records and what o9s found (e.g. the server is gone), then one key per state –
  the suggested one first, so `a r enter` fixes a stuck volume; `o` opens the full form. Other
  parameters are asked for in a form. Harmless actions confirm with `enter`; dangerous ones keep
  *Cancel* focused and confirm with `y`.
- **Dependency-aware deletes** – `ctrl+d` first shows what o9s will do (e.g. disassociate floating
  IPs → remove router interfaces → delete), what blocks it (*Show blockers* lists them) and what is
  affected. Resources of other projects and independent data (snapshots, protected images) are
  never changed implicitly – they become blockers; blocked plans never run. With `--readonly` this
  is a dry run. Pinned by tests in `internal/resource/safety_test.go`.
- **Bulk** – mark rows with `space` (`ctrl+a` for all, e.g. a filtered list of orphans) and run an
  action or delete on all of them; actions available on every marked row are offered.
- **Kubernetes** – resources of **Gardener** shoots (`kubernetes.io-cluster-*` metadata, `shoot--…`
  names) and **kOps** clusters (`KubernetesCluster`/`KopsRole`/`KopsInstanceGroup` metadata and
  `KubernetesCluster=<name>` tags) plus OCCM load balancers and floating IPs (`kube_service_…`) and
  Cinder CSI volumes (PVC namespace/name) get a **K8S** column, e.g. `prod.k8s.local control plane
  (control-plane-nova-1)`. *Clusters* lists every cluster found with its type and state (ACTIVE,
  NO NODES = hibernated?, ORPHANED = leftovers).
- **Projects** – `p` lists the projects you can use (all of them for admins), searchable by name,
  ID or description; `enter` re-authenticates into the project and reloads everything.
- **Readable errors** – errors stay until dismissed (`x`) and wrap instead of being cut off; a list
  that fails to load shows the whole error. `!` lists every message with what the toast had no
  room for: the API's message, status, request and **request ID** – the one to grep for in the
  service's logs (`c` copies it).
- **Admin and non-admin** – admin-only data (amphorae, hypervisor hosts) is requested anyway and
  degrades gracefully: `Amphorae forbidden – admin only?`, empty admin columns are hidden.

## Resources and relations

| Resource | Relations |
|---|---|
| servers | flavor, image, ports, networks, floating IPs, volumes, security groups, **amphora**, LB pool members (search) |
| load balancers | listeners, pools, **amphorae**, VIP port/subnet/network, floating IPs, VIP security groups |
| amphorae | **instance**, load balancer, ports, VIP port, image |
| listeners / pools / members / health monitors | load balancer ⇄ listeners ⇄ pools → members → **port → server**, health monitor |
| ports | device (server, router, LB, FIP), network, subnets, floating IPs, security groups, LB pool members (search) |
| networks / subnets | subnets, routers, gateway routers, LBs, servers, ports, floating IPs |
| routers / floating IPs | external network, interfaces, subnets, floating IPs / attached device, port, network, router |
| security groups | servers, ports, remote groups |
| volumes / snapshots | attached servers, snapshots, source image/snapshot/volume |
| images / flavors | servers using them |
| clusters | nodes, load balancers, floating IPs, volumes, networks, routers, security groups |

Relations work in both directions (server → amphora → LB), and dangling references (an amphora
whose VM is gone) show up as **not found** instead of disappearing.

## Development

```sh
go test ./...                         # unit + UI model tests against an in-memory fake OpenStack
go test -race ./...
source openrc && go test -tags live -run TestLive -v ./internal/resource/   # read-only smoke test
```

- `internal/cloud` – auth (clouds.yaml / OS_* via gophercloud's `clouds` parser), lazy service clients, project re-scoping
- `internal/resource` – kinds, columns, actions, delete plans and the **relation edges** (the core)
- `internal/tui` – the Bubble Tea UI: columns, relations, tree, describe, palette, project switcher,
  actions menu, delete plans, forms, LB health, console
- `internal/fakecloud` – fake Keystone/Nova/Neutron/Octavia/Cinder/Glance used by tests and `--demo`

Built on [gophercloud](https://github.com/gophercloud/gophercloud),
[Bubble Tea, Bubbles, Lip Gloss and huh](https://github.com/charmbracelet),
[chroma](https://github.com/alecthomas/chroma) and [sigs.k8s.io/yaml](https://github.com/kubernetes-sigs/yaml).

## Roadmap

See [ROADMAP.md](ROADMAP.md).

## License

[Apache-2.0](LICENSE)
