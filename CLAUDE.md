# t9s

A k9s-style terminal UI for Talos Hypervisor, written in Go with tview and tcell. See README.md for features and keys.

## Commands

    go build ./...
    go vet ./... && gofmt -l .
    go test -race ./...

Tests need no Talos host: they use an in-memory COSI state, a fake gRPC server and a simulated screen.

## Layout

- `main.go`: flags and startup
- `internal/talos`: the Talos API. `Session` holds the client; `OnNode` picks the node for a call
- `internal/model`: `View` and `Table`, one fetch function per resource type, and the VM detail page. No UI code
- `internal/ui`: `App` holds a stack of `page`s: `tablePage` for views, `textPage` for YAML, logs, details and help

To add a view, write a fetch function in `internal/model/views.go` and list it in `Views()`. Types without their own view already work through `GenericView`.

## Rules

- Only touch UI state on the UI goroutine. Background work reports through `App.update` with the context of its page, so results that arrive after the page closed are dropped. Never call `QueueUpdate` from the UI goroutine: it deadlocks.
- `Session` is shared between goroutines and must not change after `Connect`. Copy it to change the node list.
- Text from nodes and guests is untrusted. Pass it through `model.Clean` and `tview.Escape`, or `logWriter` for serial output, before it reaches the screen.
- Keep secrets masked in YAML until the user asks for them. When the sensitivity of a type is unknown, mask it.
- Deleting a VM rewrites the whole machine config. Keep the check that exactly one document disappears, and the no-reboot mode.
- Every power action and delete asks first with Cancel focused, and is refused with `-readonly`.
- Fetch functions return a usable partial table together with an error. Talos denies VM specs to anyone but `os:admin`, and the list must still work then.
- When testing against a real host, run with `-readonly`. Do not start, stop, reboot or delete VMs unless asked.

## Talos API

- The Talos docs do not describe the gRPC API. The source of truth is `github.com/siderolabs/talos/pkg/machinery`: `resources/hypervisor`, `resources/storage` and `api/machine`.
- Its version is pinned in `go.mod`. Hypervisor support starts at Talos v1.15.
- The serial console runs `talosctl`, because it needs the whole terminal.
