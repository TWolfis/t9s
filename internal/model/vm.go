package model

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/typed"
	"github.com/cosi-project/runtime/pkg/safe"

	"github.com/siderolabs/talos/pkg/machinery/hypervisorhelpers"
	"github.com/siderolabs/talos/pkg/machinery/resources/hypervisor"

	"github.com/TWolfis/t9s/internal/talos"
)

// VM joins everything a node reports about one virtual machine. Any part except Name can be nil.
type VM struct {
	Name     string
	Node     string
	Spec     *hypervisor.VirtualMachineSpec
	Status   *hypervisor.VirtualMachineStatus
	Domain   *hypervisor.VirtualMachineDomainStatus
	Override *hypervisor.VirtualMachinePowerOverride
	Disks    []*hypervisor.VirtualMachineDiskStatus
}

func listAll[T typed.DeepCopyable[T], E typed.Extension](ctx context.Context, s *talos.Session) ([]*typed.Resource[T, E], error) {
	list, err := safe.StateListAll[*typed.Resource[T, E]](ctx, s.State())
	if err != nil {
		return nil, err
	}

	var out []*typed.Resource[T, E]

	for r := range list.All() {
		out = append(out, r)
	}

	return out, nil
}

// VMs loads the virtual machines of a node.
//
// Specs can hold cloud-init secrets, so Talos only serves them to admins. Without them the result is
// still useful, so failures other than that of the main status list come with a partial result.
func VMs(ctx context.Context, s *talos.Session, node string) ([]*VM, error) {
	ctx = talos.OnNode(ctx, node)

	statuses, err := listAll[hypervisor.VirtualMachineStatusSpec, hypervisor.VirtualMachineStatusExtension](ctx, s)
	if err != nil {
		return nil, err
	}

	specs, specErr := listAll[hypervisor.VirtualMachineSpecSpec, hypervisor.VirtualMachineSpecExtension](ctx, s)
	domains, domErr := listAll[hypervisor.VirtualMachineDomainStatusSpec, hypervisor.VirtualMachineDomainStatusExtension](ctx, s)
	disks, diskErr := listAll[hypervisor.VirtualMachineDiskStatusSpec, hypervisor.VirtualMachineDiskStatusExtension](ctx, s)
	overrides, overErr := listAll[hypervisor.VirtualMachinePowerOverrideSpec, hypervisor.VirtualMachinePowerOverrideExtension](ctx, s)

	byName := map[string]*VM{}
	get := func(name string) *VM {
		if byName[name] == nil {
			byName[name] = &VM{Name: name, Node: node}
		}

		return byName[name]
	}

	for _, r := range statuses {
		get(r.Metadata().ID()).Status = r
	}

	for _, r := range specs {
		get(r.Metadata().ID()).Spec = r
	}

	for _, r := range domains {
		get(r.Metadata().ID()).Domain = r
	}

	// An override or a disk can outlive its VM; it does not make one.
	for _, r := range overrides {
		if vm := byName[r.Metadata().ID()]; vm != nil {
			vm.Override = r
		}
	}

	for _, r := range disks {
		if vm := byName[r.TypedSpec().VirtualMachine]; vm != nil {
			vm.Disks = append(vm.Disks, r)
		}
	}

	out := make([]*VM, 0, len(byName))
	for _, vm := range byName {
		out = append(out, vm)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, partial(map[string]error{"VM specs": specErr, "domains": domErr, "disks": diskErr, "power overrides": overErr})
}

func partial(errs map[string]error) error {
	var msgs []string

	for what, err := range errs {
		if err != nil {
			msgs = append(msgs, what+": "+talos.Explain(err))
		}
	}

	if msgs == nil {
		return nil
	}

	sort.Strings(msgs)

	return errors.New("incomplete: " + strings.Join(msgs, "; "))
}

// Power is the observed power state.
func (vm *VM) Power() string {
	if vm.Status == nil {
		return "unknown"
	}

	return vm.Status.TypedSpec().PowerState.String()
}

// Stage is the reconciliation stage.
func (vm *VM) Stage() string {
	if vm.Status == nil {
		return "pending"
	}

	return vm.Status.TypedSpec().Stage.String()
}

// Error is the first error reported for the VM.
func (vm *VM) Error() string {
	if vm.Status != nil && vm.Status.TypedSpec().Error != "" {
		return vm.Status.TypedSpec().Error
	}

	if vm.Domain != nil && vm.Domain.TypedSpec().Error != "" {
		return vm.Domain.TypedSpec().Error
	}

	for _, d := range vm.Disks {
		if d.TypedSpec().Error != "" {
			return "disk " + d.TypedSpec().Name + ": " + d.TypedSpec().Error
		}
	}

	return ""
}

// Health summarises the state of the VM.
func (vm *VM) Health() Health {
	if vm.Status == nil {
		return Pending
	}

	st := vm.Status.TypedSpec()

	switch {
	case st.Stage == hypervisorhelpers.VirtualMachineStageError:
		return Bad
	case st.Stage != hypervisorhelpers.VirtualMachineStageReady:
		return Pending
	case st.PowerState == hypervisorhelpers.VirtualMachinePowerStateStopped:
		return Off
	case st.PowerState == hypervisorhelpers.VirtualMachinePowerStateRunning:
		return OK
	default:
		return Pending
	}
}

// PrimaryIP is the most useful guest address: IPv4 before IPv6, never loopback or link-local.
func (vm *VM) PrimaryIP() string {
	if vm.Status == nil {
		return ""
	}

	best := ""

	for _, a := range vm.Status.TypedSpec().Addresses {
		p, err := netip.ParsePrefix(a)
		if err != nil || p.Addr().IsLoopback() || p.Addr().IsLinkLocalUnicast() {
			continue
		}

		if p.Addr().Is4() {
			return p.Addr().String()
		}

		if best == "" {
			best = p.Addr().String()
		}
	}

	return best
}

// Refs are the resources that describe the VM.
func (vm *VM) Refs() []talos.Ref {
	var out []talos.Ref

	add := func(r resource.Resource) {
		md := r.Metadata()
		out = append(out, talos.Ref{Namespace: md.Namespace(), Type: md.Type(), ID: md.ID()})
	}

	if vm.Spec != nil {
		add(vm.Spec)
	}

	if vm.Status != nil {
		add(vm.Status)
	}

	if vm.Domain != nil {
		add(vm.Domain)
	}

	if vm.Override != nil {
		add(vm.Override)
	}

	return out
}

func fetchVMs(ctx context.Context, s *talos.Session, node string) (Table, error) {
	vms, err := VMs(ctx, s, node)
	if vms == nil {
		return Table{}, err
	}

	t := Table{Columns: columns("NAME", "POWER", "STAGE", "DESIRED", ">VCPU", ">MEMORY", ">DISKS", "IP", ">SINCE", "ERROR")}

	for _, vm := range vms {
		vcpu, mem, disks := Num("-", -1), Num("-", -1), Count(len(vm.Disks))
		since := Num("-", -1)

		if vm.Spec != nil {
			spec := vm.Spec.TypedSpec()
			vcpu, mem, disks = Count(spec.CPU.Count), Size(spec.Memory.Size), Count(len(spec.Disks))
		} else if vm.Domain != nil {
			dom := vm.Domain.TypedSpec()
			vcpu, mem = Count(dom.VCPUs), Size(dom.MaxMemoryKiB*1024)
		}

		if vm.Status != nil {
			since = Since(vm.Status.TypedSpec().StateSince)
		}

		t.Rows = append(t.Rows, Row{
			Node: node, ID: vm.Name, Health: vm.Health(), Refs: vm.Refs(), Parent: vm.Name,
			Cells: []Cell{
				Text(vm.Name), Text(vm.Power()), Text(vm.Stage()), Text(vm.Desired()),
				vcpu, mem, disks, Text(dash(vm.PrimaryIP())), since, Text(vm.Error()),
			},
		})
	}

	return t, err
}

// Desired is the power state Talos works towards. A * marks an override of the machine config.
func (vm *VM) Desired() string {
	if vm.Override != nil {
		return vm.Override.TypedSpec().PowerState + "*"
	}

	if vm.Spec != nil {
		return vm.Spec.TypedSpec().PowerState
	}

	return "-"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}

	return s
}

// Section is a titled block of a detail page.
type Section struct {
	Title string
	Lines [][2]string
}

// Describe lays out a VM as a detail page.
func (vm *VM) Describe() []Section {
	add := func(s *Section, key, format string, args ...any) {
		s.Lines = append(s.Lines, [2]string{key, Clean(fmt.Sprintf(format, args...))})
	}

	state := Section{Title: "State"}
	add(&state, "Node", "%s", vm.Node)
	add(&state, "Power", "%s", vm.Power())
	add(&state, "Stage", "%s", vm.Stage())

	desired := vm.Desired()
	if vm.Override != nil {
		desired = strings.TrimSuffix(desired, "*") + " (overridden until the host reboots)"
	}

	add(&state, "Desired", "%s", desired)

	if vm.Status != nil {
		add(&state, "Since", "%s", Since(vm.Status.TypedSpec().StateSince).Text)
	}

	if e := vm.Error(); e != "" {
		add(&state, "Error", "%s", e)
	}

	out := []Section{state}

	if vm.Spec == nil {
		out = append(out, Section{Title: "Configuration", Lines: [][2]string{{"", "not available; reading it needs the os:admin role"}}})
	} else {
		out = append(out, vm.describeSpec()...)
	}

	disks := Section{Title: "Disks"}

	sizes := map[string]hypervisor.VirtualMachineDiskSpec{}
	if vm.Spec != nil {
		for _, d := range vm.Spec.TypedSpec().Disks {
			sizes[d.Name] = d
		}
	}

	for _, r := range vm.Disks {
		d := r.TypedSpec()

		line := fmt.Sprintf("%s  %s  %s", d.Phase, dash(Size(d.Size).Text), dash(d.Format))
		if d.Pool != "" {
			line += "  pool " + d.Pool
		}

		if c, ok := sizes[d.Name]; ok {
			line += fmt.Sprintf("  %s on %s, boot order %d", c.Type, c.Bus, c.BootOrder)
		}

		if d.ReadOnly {
			line += "  read-only"
		}

		add(&disks, d.Name, "%s", line)

		if d.Image.File != "" {
			add(&disks, "", "image %s/%s", d.Image.Library, d.Image.File)
		}

		if d.SourcePath != "" {
			add(&disks, "", "%s", d.SourcePath)
		}

		if d.Error != "" {
			add(&disks, "", "error: %s", d.Error)
		}
	}

	if len(disks.Lines) > 0 {
		out = append(out, disks)
	}

	if vm.Status != nil && len(vm.Status.TypedSpec().Interfaces) > 0 {
		guest := Section{Title: "Guest addresses (from the guest agent)"}

		for _, i := range vm.Status.TypedSpec().Interfaces {
			key := i.Name
			if len(i.IPAddresses) == 0 {
				add(&guest, key, "-  %s", i.HardwareAddr)
			}

			for n, ip := range i.IPAddresses {
				if n == 0 {
					add(&guest, key, "%s  %s", ip, i.HardwareAddr)
				} else {
					add(&guest, "", "%s", ip)
				}
			}
		}

		out = append(out, guest)
	}

	if vm.Domain != nil {
		d := vm.Domain.TypedSpec()
		dom := Section{Title: "Domain"}
		add(&dom, "UUID", "%s", d.UUID)
		add(&dom, "vCPUs", "%d", d.VCPUs)
		add(&dom, "Memory", "%s of %s", Bytes(d.MemoryKiB*1024), Bytes(d.MaxMemoryKiB*1024))
		out = append(out, dom)
	}

	return out
}

func (vm *VM) describeSpec() []Section {
	spec := vm.Spec.TypedSpec()
	conf := Section{Title: "Configuration"}
	add := func(key, format string, args ...any) {
		conf.Lines = append(conf.Lines, [2]string{key, Clean(fmt.Sprintf(format, args...))})
	}

	cpu := fmt.Sprint(spec.CPU.Count, " vCPU")
	if t := spec.CPU.Topology; t != nil {
		cpu += fmt.Sprintf(", %d sockets x %d cores x %d threads", t.Sockets, t.Cores, t.Threads)
	}

	if spec.CPU.Slice != "" {
		cpu += ", slice " + spec.CPU.Slice
	}

	add("CPU", "%s", cpu)

	for _, p := range spec.CPU.Pins {
		add("", "vCPU %d pinned to %s", p.VCPU, p.CPUs)
	}

	mem := Bytes(spec.Memory.Size)
	if spec.Memory.Ballooning.Enabled {
		mem += ", ballooning"
	}

	if n := spec.Memory.NUMA; n != nil {
		mem += fmt.Sprintf(", NUMA %s on nodes %s", n.Mode, n.Nodes)
	}

	add("Memory", "%s", mem)

	fw := spec.Firmware.Type
	if spec.Firmware.SecureBoot {
		fw += ", secure boot"
	}

	add("Firmware", "%s", fw)
	add("Profile", "%s", dash(spec.Profile))

	if spec.Video.Model != "" {
		add("Video", "%s, %d MiB", spec.Video.Model, spec.Video.VRAMMiB)
	}

	add("Serial console", "%s", onOff(spec.Console.Serial))
	add("VNC console", "%s", onOff(spec.Console.VNC))
	add("Guest agent", "%s", onOff(spec.Guest.Agent.Enabled))
	add("Cloud-init", "%s", onOff(spec.CloudInit != nil))

	nics := Section{Title: "Network interfaces"}
	for _, i := range spec.Interfaces {
		nics.Lines = append(nics.Lines, [2]string{Clean(i.Name), Clean(fmt.Sprintf("%s on %s  %s", i.Attachment, i.Link, i.HardwareAddr))})
	}

	if len(nics.Lines) == 0 {
		return []Section{conf}
	}

	return []Section{conf, nics}
}

func onOff(b bool) string {
	if b {
		return "enabled"
	}

	return "disabled"
}
