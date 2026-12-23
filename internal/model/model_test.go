package model

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/hypervisorhelpers"
	"github.com/siderolabs/talos/pkg/machinery/resources/hypervisor"

	"github.com/TWolfis/t9s/internal/talos"
)

// readerState refuses VM specs, as Talos does for anyone but an admin.
type readerState struct{ state.State }

func (s readerState) List(ctx context.Context, k resource.Kind, o ...state.ListOption) (resource.List, error) {
	if k.Type() == hypervisor.VirtualMachineSpecType {
		return resource.List{}, status.Error(codes.PermissionDenied, "not authorized")
	}

	return s.State.List(ctx, k, o...)
}

func fixture(t *testing.T) state.State {
	t.Helper()

	st := state.WrapCore(inmem.NewState())
	ns := hypervisor.NamespaceName

	spec := hypervisor.NewVirtualMachineSpec(ns, "web")
	spec.TypedSpec().CPU.Count = 4
	spec.TypedSpec().Memory.Size = 8 << 30
	spec.TypedSpec().PowerState = "running"
	spec.TypedSpec().Disks = []hypervisor.VirtualMachineDiskSpec{{Name: "root"}, {Name: "data"}}

	stat := hypervisor.NewVirtualMachineStatus(ns, "web")
	stat.TypedSpec().PowerState = hypervisorhelpers.VirtualMachinePowerStateStopped
	stat.TypedSpec().Stage = hypervisorhelpers.VirtualMachineStageReady
	stat.TypedSpec().Addresses = []string{"fe80::1/64", "2001:db8::1/64", "10.0.0.5/24"}

	over := hypervisor.NewVirtualMachinePowerOverride(ns, "web")
	over.TypedSpec().PowerState = "stopped"

	// A spec without a status yet: Talos has not looked at it.
	fresh := hypervisor.NewVirtualMachineSpec(ns, "new")

	for _, r := range []resource.Resource{spec, stat, over, fresh} {
		if err := st.Create(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}

	return st
}

func cells(r Row) string {
	var out []string
	for _, c := range r.Cells {
		out = append(out, c.Text)
	}

	return strings.Join(out, "|")
}

func TestVMTable(t *testing.T) {
	s := &talos.Session{Client: &client.Client{COSI: fixture(t)}}

	table, err := fetchVMs(t.Context(), s, "n1")
	if err != nil {
		t.Fatal(err)
	}

	if len(table.Rows) != 2 {
		t.Fatalf("got %d rows", len(table.Rows))
	}

	if got, want := cells(table.Rows[0]), "new|unknown|pending|-"; !strings.HasPrefix(got, "new|unknown|pending|") || table.Rows[0].Health != Pending {
		t.Errorf("got %s, want %s", got, want)
	}

	if got, want := cells(table.Rows[1]), "web|stopped|ready|stopped*|4|8GiB|2|10.0.0.5|-|"; got != want || table.Rows[1].Health != Off {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestVMTableWithoutAdmin(t *testing.T) {
	s := &talos.Session{Client: &client.Client{COSI: readerState{fixture(t)}}}

	table, err := fetchVMs(t.Context(), s, "n1")
	if err == nil || !strings.Contains(err.Error(), "VM specs: permission denied") {
		t.Errorf("the missing part is not reported: %v", err)
	}

	if len(table.Rows) != 1 || !strings.HasPrefix(cells(table.Rows[0]), "web|stopped|") {
		t.Errorf("the readable part is missing: %+v", table.Rows)
	}
}

func TestGenericView(t *testing.T) {
	rd, err := meta.NewResourceDefinition((&hypervisor.VirtualMachineStatus{}).ResourceDefinition())
	if err != nil {
		t.Fatal(err)
	}

	s := &talos.Session{Client: &client.Client{COSI: fixture(t)}}

	table, err := GenericView(rd).Fetch(t.Context(), s, "n1")
	if err != nil {
		t.Fatal(err)
	}

	if len(table.Rows) != 1 || !strings.HasPrefix(cells(table.Rows[0]), "web|stopped|ready|") {
		t.Errorf("got %+v", table.Rows)
	}
}

func TestFilterAndSort(t *testing.T) {
	rows := []Row{
		{Node: "n1", ID: "b", Cells: []Cell{Text("b"), Size(10 << 30)}},
		{Node: "n2", ID: "a", Cells: []Cell{Text("a"), Size(9 << 30)}},
		{Node: "n1", ID: "c", Cells: []Cell{Text("c"), Size(512 << 20)}},
	}
	order := func(rows []Row) (s string) {
		for _, r := range rows {
			s += r.ID
		}

		return s
	}

	for _, c := range []struct {
		col  int
		desc bool
		want string
	}{{0, false, "abc"}, {0, true, "cba"}, {1, false, "cab"}, {-1, false, "bca"}, {99, false, "bca"}} {
		if Sort(rows, c.col, c.desc); order(rows) != c.want {
			t.Errorf("sort %d %v: got %s, want %s", c.col, c.desc, order(rows), c.want)
		}
	}

	Sort(rows, 0, false)

	for q, want := range map[string]string{"": "abc", "N1": "bc", "!n1": "a", "9gib": "a", "zzz": "", "!": "abc"} {
		if got := order(Filter(rows, q)); got != want {
			t.Errorf("filter %q: got %q, want %q", q, got, want)
		}
	}
}

func TestFormat(t *testing.T) {
	for n, want := range map[uint64]string{0: "0B", 1023: "1023B", 1024: "1KiB", 1536: "1.5KiB", 20 << 30: "20GiB"} {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %s, want %s", n, got, want)
		}
	}

	for d, want := range map[time.Duration]string{
		90 * time.Second: "90s", 5 * time.Minute: "5m", 90 * time.Minute: "1h30m", 50 * time.Hour: "2d2h",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%s) = %s, want %s", d, got, want)
		}
	}

	if got := Clean("a\x1b[31m\nb\u202ec"); got != "a[31m bc" {
		t.Errorf("Clean left %q", got)
	}
}
