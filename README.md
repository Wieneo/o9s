# o9s

> [!WARNING]
> **This project is vibe coded and has not been tested in production.** It was written with an AI
> assistant and tested against an in-memory fake OpenStack plus read-only checks on a real cloud.
> The actions (delete, cleanup steps, reset state, failover, …) have **not** been exercised against a
> real cloud. Use `--readonly` (deletes become dry runs) until you trust it, and double-check plans
> before confirming them.

A k9s-style terminal UI for OpenStack that puts **resource dependencies** first:
load balancer → amphorae → compute instances → ports → networks, and back.
It answers *what is this?* (`:find 10.0.0.31`), *what depends on it?* (relations tree, delete impact),
and *how do I clean it up safely?* (`:orphans`, dependency-aware deletes).

```
▾ lb web-lb  ACTIVE/ONLINE  10.0.0.30
├──▾ Listeners (1)
│  └──▸ listener http-80  HTTP:80  ACTIVE/ONLINE
├──▾ Amphorae (2)
│  ├──▾ amphora 9cee7f7f-…  MASTER  ALLOCATED  172.16.0.5
│  │  ├──▾ Instance (1)
│  │  │  └──▾ server amphora-9cee7f7f-…  ACTIVE  172.16.0.5, 10.0.0.31
│  │  │     ├──▸ Ports (2)
│  │  │     └──▸ Networks (2)
│  │  └──▸ VIP port (1)
│  └──▸ amphora 2036f6ce-…  BACKUP  ALLOCATED  172.16.0.6
└──▾ Floating IPs (1)
```

## Install & run

```sh
go install github.com/Wieneo/o9s/cmd/o9s@latest   # or: go build -o bin/o9s ./cmd/o9s

source my-project-openrc.sh && o9s     # OS_* variables (Horizon openrc)
o9s --cloud prod                       # clouds.yaml entry (or OS_CLOUD)
o9s --readonly                         # disable every action that changes something
o9s --demo                             # built-in fake cloud – safe to try actions
```

Flags: `--cloud/--os-cloud`, `--region`, `--readonly`, `--refresh 15s`, `--command lb`, `--demo`.

Credentials use the same sources as `python-openstackclient`: `clouds.yaml`/`secure.yaml`
(`OS_CLIENT_CONFIG_FILE`, `./`, `~/.config/openstack/`, `/etc/openstack/`) or `OS_*` variables,
including `OS_USER_DOMAIN_*`/`OS_PROJECT_DOMAIN_*` and application credentials.

## Keys

| Where | Key | Action |
|---|---|---|
| everywhere | `:lb` `:srv` `:amp` `:fip` … | switch resource view (tab completes, `:srv web` also filters) |
| | `:find <q>` or `:<ip/id>` | what is this? IP, UUID, MAC or text across all resources |
| | `:orphans` | leftovers and broken resources (see below) |
| | `:clusters` | Kubernetes clusters / Gardener shoots in the project |
| | `/` | filter rows (`esc` clears) |
| | `0` | toggle current project / all projects (admin) |
| | `esc` · `?` · `:q` | back · help · quit |
| tables | `enter` | relations tree (`:projects`/`:clouds`: switch to it) |
| | `d` / `l` / `c` | describe (YAML) / console log / copy ID |
| | `a` / `ctrl-d` | actions menu / delete (on all marked rows) |
| | `space` · `ctrl-a` · `esc` | mark row · mark all visible · clear marks |
| | `s` | LB health tree (on load balancers) |
| | `N` `A` `S` · `ctrl-r` · `ctrl-w` | sort by name/age/status · refresh · full/short IDs |
| relations tree | `enter` `→` `←` | expand / collapse – relations load lazily |
| | `o` | open: a relation group as a table, or a resource as a new tree |
| | `e` | show/hide empty relations |
| | `d a l s c ctrl-d ctrl-r` | describe, actions, logs, lb status, copy, delete, reload node |

Every action asks for confirmation (Cancel is focused); `--readonly` disables them all.

## Dependency-aware deletes

`ctrl-d` first works out what the delete involves and shows it before anything happens:

- **Cleanup steps** o9s runs in order – e.g. for a router: disassociate the floating IPs routed
  through it → remove its interfaces → delete. Volumes are detached (waiting until `available`),
  stale attachments to deleted servers and stuck states are reset; security groups are removed from
  the ports using them; a load balancer with listeners/pools becomes a cascade delete; deleting one
  subnet of a dual-stack network only removes that subnet's IPs and router interface.
- **Blockers** it will not touch – e.g. servers still plugged into a network, the LB owning a VIP
  port, the server booting from a root volume. *Show blockers* opens them as a table.
- **Impact** on things that survive – floating IPs that get disassociated, pool members that will
  point at a deleted server, subnets that lose their route, servers that lose firewall rules, and
  volumes that Nova deletes with a server (`delete_on_termination`).

**Safety rules** (each pinned by a test in `internal/resource/safety_test.go`):

- Resources of **other projects** are never changed automatically – their ports, routers, router
  gateways and floating IPs become blockers, even for admins and on shared networks.
- **Independent data** is never deleted implicitly – volume snapshots and protected images block
  until you delete/unprotect them explicitly.
- Blocked plans never run; with marked rows only the unblocked ones run.
- Steps run in order and stop at the first error; finished steps are **not** rolled back. Plans are
  computed when the dialog opens, so re-open it if the cloud changed in between.

With `--readonly` the same dialog is a **dry run** – useful to explore dependencies in production.
Marked rows (`space`, `ctrl-a`) are planned and deleted together; blocked ones are skipped.

## Find, orphans, status, Kubernetes

- **`:find`** – an IP finds ports and what is plugged into them, floating IPs (both sides), LB VIPs,
  amphora IPs, router gateways and the containing subnets; a UUID is looked up in every service;
  a MAC finds the port; any other text searches names and columns of all resources.
- **`:orphans`** – unattached floating IPs and volumes, ports without (existing) devices, unused
  security groups, routers without interfaces, LBs in ERROR or stuck in PENDING, servers and
  amphorae in ERROR, amphorae whose VM is gone, and resources of Kubernetes clusters that no longer
  exist. Mark and bulk-delete them in one go.
- **LB health** (`s` on a load balancer) – Octavia's status tree (listeners → pools → health
  monitor and members), refreshed every 5s: the quickest answer to *why is it DEGRADED?* and to
  follow a failover.
- **Stuck volumes** – volumes show how long they sit in a transitional state (`detaching (3h)`),
  and `:orphans` reports volumes/snapshots stuck for over 15 minutes, attachments to deleted servers
  and Nova/Cinder disagreeing about an attachment. Actions: *Set properties…* (`openstack volume
  set`: name, description, size, type/retype, bootable, read-only), *Reset state…*
  (`--state`/`--attached`/`--detached`, pre-filled with the usual fix, works on marked rows),
  *Force detach*, *Force delete*; snapshots get *Reset state…* and *Force delete*.
- **Gardener / Kubernetes** – nodes and root disks (`kubernetes.io-cluster-*` metadata), node ports
  (tags), OCCM load balancers, listeners, pools and floating IPs (`kube_service_…` names and
  descriptions), Cinder CSI volumes (PVC namespace/name) and shoot infrastructure (`shoot--…` names)
  get a **K8S** column and a ⎈ label in trees. `:clusters` lists the clusters found (ACTIVE,
  NO NODES = hibernated?, ORPHANED = leftovers) and `enter` shows everything belonging to one.

## Resources and relations

| Resource (`:` aliases) | Relations | Actions |
|---|---|---|
| servers (`srv`, `vm`) | flavor, image, ports, networks, floating IPs, volumes, security groups, **amphora**, LB pool members (lazy) | start, stop, reboot soft/hard, delete, console log |
| loadbalancers (`lb`) | listeners, pools, **amphorae**, VIP port/subnet/network, floating IPs, VIP security groups | failover, delete, delete cascade |
| amphorae (`amp`) | **instance**, load balancer, ports, VIP port, image | failover |
| listeners / pools / members / healthmonitors | load balancer ⇄ listeners ⇄ pools → members → **port → server**, health monitor | delete |
| ports | device (server, router, LB, FIP), network, subnets, floating IPs, security groups | delete |
| networks / subnets | subnets, routers, gateway routers, LBs, servers, ports, floating IPs (lazy for big ones) | delete |
| routers / floatingips (`fip`) | external network, interfaces, subnets, floating IPs / attached device, port, network, router | delete, disassociate (FIP) |
| securitygroups (`sg`) | servers, ports, remote groups | delete |
| volumes / snapshots | attached servers, snapshots, source image/snapshot/volume | set properties, reset state, detach, force detach, delete, force delete |
| images / flavors | servers using them | delete, protect/unprotect (images) |
| projects / clouds | – | `enter` switches |
| clusters (`k8s`, `shoots`) | nodes, load balancers, floating IPs, volumes, networks, routers, security groups | – |

Relations work in both directions (server → amphora → LB), cycles are suppressed, and dangling
references (e.g. an amphora whose VM is gone) show up as **not found** instead of disappearing.

### Admin and non-admin

Everything works for normal project members. Admin-only data (amphorae, all-projects lists,
hypervisor hosts) is requested anyway and degrades gracefully: the tree shows
`Amphorae forbidden – admin only?`, reverse lookups that only make sense for admins stay quiet,
and empty admin columns are hidden.

## Development

```sh
go test ./...                         # unit + UI tests against an in-memory fake OpenStack
go test -race ./...
source openrc && go test -tags live -run TestLive -v ./internal/resource/   # read-only smoke test
```

- `internal/cloud` – auth (clouds.yaml / OS_* via gophercloud's `clouds` parser), lazy service clients, project re-scoping
- `internal/resource` – kinds, columns, actions and the **relation edges** (the core)
- `internal/ui` – tview app: tables, relations tree, describe/console views, dialogs
- `internal/fakecloud` – fake Keystone/Nova/Neutron/Octavia/Cinder/Glance used by tests and `--demo`

Built on [gophercloud](https://github.com/gophercloud/gophercloud), [tview](https://github.com/rivo/tview)/[tcell](https://github.com/gdamore/tcell),
[chroma](https://github.com/alecthomas/chroma) and [sigs.k8s.io/yaml](https://github.com/kubernetes-sigs/yaml).

## Roadmap

See [ROADMAP.md](ROADMAP.md).

## License

[Apache-2.0](LICENSE)
