# t9s

A terminal UI for [Talos Hypervisor](https://docs.siderolabs.com/hypervisor/overview/what-is-talos-hypervisor), in the style of [k9s](https://github.com/derailed/k9s).
It uses the Talos API with your talosconfig, and is built with tview and tcell.

Hosts need Talos v1.15 or later.

```
╔════════════════════════════════ vms[2] ═════════════════════════════════╗
║NAME↑ POWER   STAGE DESIRED  VCPU MEMORY DISKS IP        SINCE ERROR     ║
║db    stopped ready stopped*    4   8GiB     2 -          2h5m           ║
║web   running ready running     2   4GiB     1 10.0.0.21  3d4h           ║
╚═════════════════════════════════════════════════════════════════════════╝
```

- Live tables of VMs, disks, storage pools, volumes, images and hosts, across several nodes
- Serial logs, serial console, VNC and screenshots
- Start, stop, reboot and delete, with confirmation
- Save a VM's config to a file
- Any other Talos resource, by the names `talosctl get` uses

This is an independent project, not affiliated with Sidero Labs or k9s.

## Install

    go install github.com/TWolfis/t9s@latest

Or, from a clone, `go install .`. It needs the Go version in `go.mod`.

## Run

    t9s                         # current talosconfig context
    t9s -context lab -n 10.0.0.5,10.0.0.6
    t9s -readonly -c disks

`t9s -h` lists all flags. `-readonly` disables start, stop, reboot and delete.

## Views

| Command | Shows |
|---|---|
| `:vms` | virtual machines |
| `:disks [vm]` | VM disks |
| `:profiles` | VM hardware profiles |
| `:pools`, `:volumes [pool]` | storage pools and their volumes |
| `:libraries` or `:contentstores`, `:images [library]` | content libraries and their images |
| `:nodes`, `:node <address>\|all` | hosts, or switch host |
| `:contexts`, `:ctx <name>` | talosconfig contexts, or switch context |
| `:vnc` | open VNC proxies |
| `:resources` | every resource type of the node |
| `:<type> [filter]` | any type that `talosctl get` knows, such as `:links` |

Press `?` for the keys of the current view.

## Virtual machines

| Key | Action |
|---|---|
| `enter` | describe |
| `y` | YAML; cloud-init data is hidden until you press `x` |
| `l` | follow the serial log |
| `d` | disks |
| `c` | serial console, `Ctrl-]` returns; needs `talosctl` in your `PATH` |
| `v` | VNC proxy on a local port |
| `p` | save a screenshot in the current directory |
| `Ctrl-S` | save the VM's config in the current directory |
| `Ctrl-D` | delete the VM; asks first and offers to save its config |
| `S` `T` `K` `R` | start, stop, force stop, reboot; each asks first |

Start and stop override the machine config until the host reboots. The DESIRED column marks an override with `*`.

A saved config is a `VirtualMachineConfig` document. It includes any cloud-init secrets, so only you can read the file. To create the VM again:

    talosctl patch machineconfig --nodes <host> --patch @web-20260102-150405.000.yaml

Deleting removes that document from the host's machine config. Talos turns the VM off at once and keeps its disk files in the storage pool. A new VM with the same VM and disk names in the same pool uses them again.

## Roles

- `os:admin`: everything.
- `os:operator`: power actions, but no console, logs or VNC.
- Without `os:admin`, Talos does not serve VM specs, so some columns stay empty and the status line says why.

## Status

Early. Viewing, logs and screenshots were tried on a Talos v1.15.0-rc.0 host. Power actions and VNC have only been tested against a fake server, deleting only as a dry run on a real host, and Omni contexts have not been tested.

## Code

- `internal/talos`: API client, power, logs, VNC, screenshots, YAML
- `internal/model`: views and VM details
- `internal/ui`: the interface

The Talos client library is pinned to v1.15.0-rc.0 in `go.mod`.

Run the tests with `go test -race ./...`; they need no Talos host. [CLAUDE.md](CLAUDE.md) has notes for contributors and coding agents.

## License

[BSD 3-Clause](LICENSE)
