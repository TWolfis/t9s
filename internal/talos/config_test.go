package talos

import (
	"context"
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
)

const testConfig = `apiVersion: v1alpha1
kind: HostnameConfig
hostname: host1
auto: "off"
---
apiVersion: v1alpha1
kind: VirtualMachineConfig
name: web
powerState: running
cpu:
  count: 2
memory:
  size: 2GiB
guest:
  cloudInit:
    pool: fast
    userData: "password: hunter2"
---
apiVersion: v1alpha1
kind: VirtualMachineConfig
name: web2
powerState: stopped
cpu:
  count: 1
memory:
  size: 1GiB
---
apiVersion: v1alpha1
kind: StoragePoolConfig
name: web
volume:
  name: fast
`

type fakeMachine struct {
	machine.MachineServiceClient
	applied *machine.ApplyConfigurationRequest
}

func (f *fakeMachine) ApplyConfiguration(_ context.Context, r *machine.ApplyConfigurationRequest, _ ...grpc.CallOption) (*machine.ApplyConfigurationResponse, error) {
	f.applied = r

	return &machine.ApplyConfigurationResponse{}, nil
}

func configSession(t *testing.T) (*Session, *fakeMachine) {
	t.Helper()

	cfg, err := configloader.NewFromBytes([]byte(testConfig))
	if err != nil {
		t.Fatal(err)
	}

	st := memState(t)
	if err = st.Create(t.Context(), configres.NewMachineConfig(cfg)); err != nil {
		t.Fatal(err)
	}

	m := &fakeMachine{}

	return &Session{Client: &client.Client{COSI: st, MachineClient: m}}, m
}

func TestDeleteVM(t *testing.T) {
	s, m := configSession(t)

	if err := s.DeleteVM(t.Context(), "n1", "web"); err != nil {
		t.Fatal(err)
	}

	if m.applied.GetMode() != machine.ApplyConfigurationRequest_NO_REBOOT || m.applied.GetDryRun() {
		t.Errorf("applied with mode %s, dry run %v", m.applied.GetMode(), m.applied.GetDryRun())
	}

	next, err := configloader.NewFromBytes(m.applied.GetData())
	if err != nil {
		t.Fatal(err)
	}

	var kinds []string
	for _, d := range next.Documents() {
		kinds = append(kinds, d.Kind())
	}

	// The pool with the same name and the VM with a similar one must survive.
	if got := strings.Join(kinds, " "); got != "HostnameConfig VirtualMachineConfig StoragePoolConfig" {
		t.Errorf("left with %s", got)
	}

	if _, err := vmDocument(next, "web2"); err != nil {
		t.Error(err)
	}
}

func TestDeleteUnknownVM(t *testing.T) {
	s, m := configSession(t)

	if err := s.DeleteVM(t.Context(), "n1", "we"); err == nil || m.applied != nil {
		t.Errorf("got %v, applied %v", err, m.applied)
	}
}

func TestSaveVMConfig(t *testing.T) {
	s, _ := configSession(t)
	dir := t.TempDir()

	path, err := s.SaveVMConfig(t.Context(), "n1", "web", dir)
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// The file has to be enough to create the VM again.
	cfg, err := configloader.NewFromBytes(data)
	if err != nil {
		t.Fatalf("%v:\n%s", err, data)
	}

	if _, err = vmDocument(cfg, "web"); err != nil || len(cfg.Documents()) != 1 || !strings.Contains(string(data), "hunter2") {
		t.Errorf("incomplete (%v):\n%s", err, data)
	}

	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("the file has mode %s but holds secrets", info.Mode())
	}

	if _, err = s.SaveVMConfig(t.Context(), "n1", "nope", dir); err == nil {
		t.Error("saved a VM that does not exist")
	}
}
