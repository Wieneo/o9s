# Roadmap

Ideas for o9s that are not built yet, roughly by value.

## Operations
- **Host impact (admin)** – hypervisor → servers → amphorae → load balancers, so maintenance on a
  compute node shows which LBs fail over; network agents → routers → hosts for L3 agents.
- **Server history** – Nova instance actions (who rebooted/migrated/resized and when) as the k9s
  "events" equivalent.
- **Remote access** – ssh to a server via its floating IP and open the noVNC console URL in the
  browser (key still to pick; `s` is the LB status tree).
- **Action log** – append every executed action to `~/.local/state/o9s/actions.log`.

## Resources
- Heat stacks, Designate zones/recordsets, Swift containers
- Admin views: hypervisors, compute services, network agents, quotas
- L7 policies, server groups, keypairs, trunks
- Create/edit forms (e.g. attach floating IP, add pool member)

## Usability
- Config file for skins, key bindings and default views
- Large clouds: caching and paging for all-projects listings (image list is capped at 1000)

## Housekeeping
- git repository, CI (tests, vet, race detector)
- Releases with goreleaser and a Homebrew tap
