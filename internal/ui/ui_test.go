package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/gdamore/tcell/v2"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/hypervisorhelpers"
	"github.com/siderolabs/talos/pkg/machinery/resources/hypervisor"

	"github.com/TWolfis/t9s/internal/talos"
)

type fakeHV struct {
	machine.HypervisorServiceClient
	stops chan bool
}

func (f fakeHV) Stop(_ context.Context, r *machine.VirtualMachineStopRequest, _ ...grpc.CallOption) (*machine.VirtualMachineStopResponse, error) {
	f.stops <- r.GetForce()

	return &machine.VirtualMachineStopResponse{}, nil
}

type fakeMachine struct{ machine.MachineServiceClient }

func (fakeMachine) Version(context.Context, *emptypb.Empty, ...grpc.CallOption) (*machine.VersionResponse, error) {
	return &machine.VersionResponse{Messages: []*machine.Version{{Version: &machine.VersionInfo{Tag: "v9.9.9"}}}}, nil
}

type harness struct {
	t      *testing.T
	app    *App
	screen tcell.SimulationScreen
	stops  chan bool
}

func start(t *testing.T, cfg Config) *harness {
	t.Helper()

	st := state.WrapCore(inmem.NewState())

	for _, name := range []string{"web", "db[red]"} {
		vm := hypervisor.NewVirtualMachineStatus(hypervisor.NamespaceName, name)
		vm.TypedSpec().PowerState = hypervisorhelpers.VirtualMachinePowerStateRunning
		vm.TypedSpec().Stage = hypervisorhelpers.VirtualMachineStageReady

		var r resource.Resource = vm
		if err := st.Create(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}

	h := &harness{t: t, screen: tcell.NewSimulationScreen("UTF-8"), stops: make(chan bool, 4)}
	c := &client.Client{COSI: st, HypervisorClient: fakeHV{stops: h.stops}, MachineClient: fakeMachine{}}
	cfg.Refresh = 50 * time.Millisecond

	if err := h.screen.Init(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	h.app = New(ctx, &talos.Session{Client: c, ContextName: "lab", Nodes: []string{"n1"}}, cfg)
	h.app.SetScreen(h.screen)
	h.screen.SetSize(160, 40)

	done := make(chan struct{})

	go func() {
		defer close(done)

		h.app.Run() //nolint:errcheck
	}()

	t.Cleanup(func() {
		h.app.Stop()
		<-done
		cancel()
	})

	return h
}

func (h *harness) text() string {
	var b strings.Builder

	h.app.QueueUpdate(func() {
		cells, w, _ := h.screen.GetContents()
		for i, c := range cells {
			if i%w == 0 {
				b.WriteByte('\n')
			}

			b.WriteString(string(c.Runes))
		}
	})

	return b.String()
}

func (h *harness) wait(want string) {
	h.t.Helper()

	for range 200 {
		if strings.Contains(h.text(), want) {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	h.t.Fatalf("%q did not appear on:\n%s", want, h.text())
}

func (h *harness) keys(s string) {
	for _, r := range s {
		h.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
	}
}

func (h *harness) press(k tcell.Key) { h.app.QueueEvent(tcell.NewEventKey(k, 0, tcell.ModNone)) }

func TestListFilterAndDescribe(t *testing.T) {
	h := start(t, Config{})
	h.wait("vms[2]")
	h.wait("v9.9.9")
	h.wait("db[red]") // names are not markup

	h.keys("/web")
	h.press(tcell.KeyEnter)
	h.wait("vms[1/2]")

	h.press(tcell.KeyEnter)
	h.wait("vm web")
	h.wait("needs the os:admin role")

	h.press(tcell.KeyEsc)
	h.wait("vms[1/2]")
	h.press(tcell.KeyEsc)
	h.wait("vms[2]")
}

func TestStopNeedsConfirmation(t *testing.T) {
	h := start(t, Config{})
	h.wait("vms[2]")
	h.keys("/web")
	h.press(tcell.KeyEnter)
	h.wait("vms[1/2]")

	// Cancel has the focus.
	h.keys("K")
	h.wait("Force web on node n1 off?")
	h.press(tcell.KeyEnter)
	h.keys("T")
	h.wait("Ask the guest of web")

	if len(h.stops) != 0 {
		t.Fatal("cancelling still stopped the VM")
	}

	h.press(tcell.KeyRight)
	h.press(tcell.KeyEnter)
	h.wait("stop requested for web")

	if force := <-h.stops; force {
		t.Error("stop was forced")
	}
}

func TestReadOnly(t *testing.T) {
	h := start(t, Config{ReadOnly: true})
	h.wait("vms[2]")
	h.keys("T")
	h.wait("t9s runs read-only")

	if strings.Contains(h.text(), "force stop") {
		t.Error("power keys are offered")
	}
}

func TestCommands(t *testing.T) {
	h := start(t, Config{})
	h.wait("vms[2]")
	h.keys(":disks web")
	h.press(tcell.KeyEnter)
	h.wait("disks(web)[0]")
	h.keys(":vnc")
	h.press(tcell.KeyEnter)
	h.wait("vnc[0]")
	h.keys(":nonsense")
	h.press(tcell.KeyEnter)
	h.wait("not registered")
	h.keys(":vm")
	h.press(tcell.KeyTab)
	h.press(tcell.KeyEnter)
	h.wait("vms[2]")
}

func TestLogWriter(t *testing.T) {
	const in = "a\x1b[1;31mred\x1b[0m\r\n\x1b]0;title\x07b\x1bPdata\x1b\\c\x1b(Bd\x07\x9b é…\x1b]unterminated\nend"

	want := "ared\nbcd� é…\nend"

	// Every way to split the stream has to give the same result.
	for size := 1; size <= len(in); size++ {
		var out strings.Builder

		w := &logWriter{emit: func(s string) { out.WriteString(s) }}
		for i := 0; i < len(in); i += size {
			w.Write([]byte(in[i:min(i+size, len(in))])) //nolint:errcheck
		}

		if out.String() != want {
			t.Fatalf("chunks of %d: got %q, want %q", size, out.String(), want)
		}
	}
}
