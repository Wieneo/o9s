# Roadmap

Ideas for o9s that are not built yet, roughly by value.

## UI
- Cloud switching, all-projects toggle for admins.
- Marks and actions in the full relations tree (`t`).
- Delete progress per step in the UI (today: a toast when done).

## Operations
- **More consistency checks** – Cinder attachment records (API ≥ 3.27) that are reserved or have no
  host connection, ports bound to hosts that no longer exist, HA routers without an active L3 agent,
  amphora VMs on disabled hypervisors; "consistent again" detection across refreshes.
- **Host impact (admin)** – hypervisor → servers → amphorae → load balancers, so maintenance on a
  compute node shows which LBs fail over; network agents → routers → hosts for L3 agents.
- **Server history** – Nova instance actions (who rebooted/migrated/resized and when).
- **Remote access** – ssh to a server via its floating IP and open the noVNC console URL.
- **Action log** – append every executed action to `~/.local/state/o9s/actions.log`.

## Resources
- Heat stacks, Designate zones/recordsets, Swift containers
- Admin views: hypervisors, compute services, network agents, quotas
- L7 policies, server groups, keypairs, trunks
- Create/edit forms (e.g. attach floating IP, add pool member)

## Usability
- Config file for colours, key bindings and the sidebar's kinds
- Large clouds: caching and paging for all-projects listings (image list is capped at 1000)

## Housekeeping
- CI (tests, vet, race detector)
- Releases with goreleaser and a Homebrew tap
