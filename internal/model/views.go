package model

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"go.yaml.in/yaml/v4"
	"k8s.io/client-go/util/jsonpath"

	"github.com/siderolabs/talos/pkg/machinery/resources/hardware"
	"github.com/siderolabs/talos/pkg/machinery/resources/hypervisor"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"github.com/siderolabs/talos/pkg/machinery/resources/storage"

	"github.com/TWolfis/t9s/internal/talos"
)

// Views lists the built-in views. The first one is the default.
func Views() []View {
	return []View{
		{Name: "vms", Aliases: []string{"vm", "virtualmachines"}, Help: "virtual machines", Kind: KindVM, Fetch: fetchVMs},
		DiskView(""),
		{Name: "profiles", Aliases: []string{"profile", "vmprofiles"}, Help: "VM hardware profiles", Fetch: fetchProfiles},
		{Name: "pools", Aliases: []string{"pool", "storagepools"}, Help: "storage pools", Kind: KindPool, Fetch: fetchPools},
		VolumeView(""),
		{Name: "libraries", Aliases: []string{"library", "lib", "contentlibraries", "contentstores", "contentstore", "cs"}, Help: "content libraries", Kind: KindLibrary, Fetch: fetchLibraries},
		ImageView(""),
		{Name: "nodes", Aliases: []string{"node", "no"}, Help: "hypervisor hosts", Kind: KindNode, Fetch: fetchNode},
		{Name: "contexts", Aliases: []string{"context", "ctx"}, Help: "talosconfig contexts", Kind: KindContext, Local: true, Fetch: fetchContexts},
		{Name: "resources", Aliases: []string{"rd", "aliases"}, Help: "every resource type of the node", Kind: KindDefinition, Fetch: fetchDefinitions},
	}
}

func refOf(r resource.Resource) []talos.Ref {
	md := r.Metadata()

	return []talos.Ref{{Namespace: md.Namespace(), Type: md.Type(), ID: md.ID()}}
}

// phaseHealth colours resources that report a phase and an error.
func phaseHealth(phase, err string) Health {
	switch {
	case err != "" || phase == "failed" || phase == "error":
		return Bad
	case phase == "ready" || phase == "succeeded":
		return OK
	default:
		return Pending
	}
}

// DiskView lists VM disks, of one VM when vm is set.
func DiskView(vm string) View {
	return View{
		Name: "disks", Aliases: []string{"disk", "vmdisks"}, Help: "VM disks", Scope: vm,
		Fetch: func(ctx context.Context, s *talos.Session, node string) (Table, error) {
			list, err := listAll[hypervisor.VirtualMachineDiskStatusSpec, hypervisor.VirtualMachineDiskStatusExtension](talos.OnNode(ctx, node), s)
			if err != nil {
				return Table{}, err
			}

			t := Table{Columns: columns("VM", "DISK", "PHASE", "POOL", ">SIZE", "FORMAT", "SOURCE", "IMAGE", "ERROR")}

			for _, r := range list {
				d := r.TypedSpec()
				if vm != "" && d.VirtualMachine != vm {
					continue
				}

				image := ""
				if d.Image.File != "" {
					image = d.Image.Library + "/" + d.Image.File
				}

				t.Rows = append(t.Rows, Row{
					Node: node, ID: r.Metadata().ID(), Refs: refOf(r), Parent: d.VirtualMachine,
					Health: phaseHealth(d.Phase.String(), d.Error),
					Cells: []Cell{
						Text(d.VirtualMachine), Text(d.Name), Text(d.Phase.String()), Text(dash(d.Pool)), Size(d.Size),
						Text(dash(d.Format)), Text(dash(d.SourcePath)), Text(dash(image)), Text(d.Error),
					},
				})
			}

			return t, nil
		},
	}
}

func fetchProfiles(ctx context.Context, s *talos.Session, node string) (Table, error) {
	list, err := listAll[hypervisor.VirtualMachineProfileSpecSpec, hypervisor.VirtualMachineProfileSpecExtension](talos.OnNode(ctx, node), s)
	if err != nil {
		return Table{}, err
	}

	t := Table{Columns: columns("NAME", "BUILTIN", "MACHINE", "CPU MODE", "MODEL", ">FEATURES")}

	for _, r := range list {
		p := r.TypedSpec()
		t.Rows = append(t.Rows, Row{Node: node, ID: r.Metadata().ID(), Refs: refOf(r), Cells: []Cell{
			Text(r.Metadata().ID()), Text(fmt.Sprint(p.Builtin)), Text(p.Machine), Text(p.CPU.Mode.String()),
			Text(dash(p.CPU.Model)), Count(len(p.CPU.Features)),
		}})
	}

	return t, nil
}

func fetchPools(ctx context.Context, s *talos.Session, node string) (Table, error) {
	ctx = talos.OnNode(ctx, node)

	list, err := listAll[storage.StoragePoolStatusSpec, storage.StoragePoolStatusExtension](ctx, s)
	if err != nil {
		return Table{}, err
	}

	volumes, volErr := listAll[storage.StoragePoolVolumeStatusSpec, storage.StoragePoolVolumeStatusExtension](ctx, s)
	count, used := map[string]int{}, map[string]uint64{}

	for _, v := range volumes {
		count[v.TypedSpec().Pool]++
		used[v.TypedSpec().Pool] += v.TypedSpec().Capacity
	}

	t := Table{Columns: columns("NAME", "PHASE", ">VOLUMES", ">PROVISIONED", "USER VOLUME", "PATH", "ERROR")}

	for _, r := range list {
		p, id := r.TypedSpec(), r.Metadata().ID()
		t.Rows = append(t.Rows, Row{
			Node: node, ID: id, Refs: refOf(r), Parent: id, Health: phaseHealth(p.Phase.String(), p.Error),
			Cells: []Cell{
				Text(id), Text(p.Phase.String()), Count(count[id]), Size(used[id]),
				Text(p.VolumeName), Text(p.TargetPath), Text(p.Error),
			},
		})
	}

	return t, partial(map[string]error{"volumes": volErr})
}

// VolumeView lists storage pool volumes, of one pool when pool is set.
func VolumeView(pool string) View {
	return View{
		Name: "volumes", Aliases: []string{"volume", "vol"}, Help: "volumes in storage pools", Scope: pool,
		Fetch: func(ctx context.Context, s *talos.Session, node string) (Table, error) {
			list, err := listAll[storage.StoragePoolVolumeStatusSpec, storage.StoragePoolVolumeStatusExtension](talos.OnNode(ctx, node), s)
			if err != nil {
				return Table{}, err
			}

			t := Table{Columns: columns("POOL", "NAME", "PHASE", "COPY", ">CAPACITY", "FORMAT", "PATH", "ERROR")}

			for _, r := range list {
				v := r.TypedSpec()
				if pool != "" && v.Pool != pool {
					continue
				}

				copied := "-"
				if v.Copy != nil {
					copied = v.Copy.Phase.String()
				}

				t.Rows = append(t.Rows, Row{
					Node: node, ID: r.Metadata().ID(), Refs: refOf(r), Parent: v.Pool,
					Health: phaseHealth(v.Phase.String(), v.Error),
					Cells: []Cell{
						Text(v.Pool), Text(v.Name), Text(v.Phase.String()), Text(copied), Size(v.Capacity),
						Text(dash(v.Format)), Text(v.Path), Text(v.Error),
					},
				})
			}

			return t, nil
		},
	}
}

func fetchLibraries(ctx context.Context, s *talos.Session, node string) (Table, error) {
	list, err := listAll[hypervisor.ContentLibraryStatusSpec, hypervisor.ContentLibraryStatusExtension](talos.OnNode(ctx, node), s)
	if err != nil {
		return Table{}, err
	}

	t := Table{Columns: columns("NAME", "PHASE", ">IMAGES", ">SIZE", "USER VOLUME", "PATH", "ERROR")}
	errs := map[string]error{}

	for _, r := range list {
		l, id := r.TypedSpec(), r.Metadata().ID()
		count, size := Num("-", -1), Num("-", -1)

		// A library that is not ready has no contents to list.
		if l.Phase == hypervisor.ContentLibraryPhaseReady {
			images, err := s.Images(ctx, node, id)
			if err != nil {
				errs["library "+id] = err
			} else {
				var total uint64
				for _, img := range images {
					total += img.Size
				}

				count, size = Count(len(images)), Size(total)
			}
		}

		t.Rows = append(t.Rows, Row{
			Node: node, ID: id, Refs: refOf(r), Parent: id, Health: phaseHealth(l.Phase.String(), l.Error),
			Cells: []Cell{Text(id), Text(l.Phase.String()), count, size, Text(l.VolumeName), Text(l.Path), Text(l.Error)},
		})
	}

	return t, partial(errs)
}

// ImageView lists images, of one content library when library is set.
func ImageView(library string) View {
	return View{
		Name: "images", Aliases: []string{"image", "img"}, Help: "images in content libraries", Scope: library,
		Fetch: func(ctx context.Context, s *talos.Session, node string) (Table, error) {
			libraries := []string{library}

			if library == "" {
				libraries = nil

				list, err := listAll[hypervisor.ContentLibraryStatusSpec, hypervisor.ContentLibraryStatusExtension](talos.OnNode(ctx, node), s)
				if err != nil {
					return Table{}, err
				}

				for _, r := range list {
					libraries = append(libraries, r.Metadata().ID())
				}
			}

			t := Table{Columns: columns("LIBRARY", "NAME", ">SIZE", "DIGEST")}
			errs := map[string]error{}

			for _, lib := range libraries {
				images, err := s.Images(ctx, node, lib)
				if err != nil {
					errs["library "+lib] = err
				}

				for _, img := range images {
					t.Rows = append(t.Rows, Row{
						Node: node, ID: lib + "/" + img.Digest, Parent: lib,
						Cells: []Cell{Text(lib), Text(dash(strings.Join(img.Names, ", "))), Size(img.Size), Text(img.Digest)},
					})
				}
			}

			return t, partial(errs)
		},
	}
}

func fetchNode(ctx context.Context, s *talos.Session, node string) (Table, error) {
	ctx = talos.OnNode(ctx, node)

	version, err := s.Client.Version(ctx)
	if err != nil {
		return Table{}, err
	}

	t := Table{Columns: columns("ADDRESS", "HOSTNAME", "TALOS", "ARCH", "LIBVIRTD", ">CORES", ">THREADS", ">MEM USED", ">MEM TOTAL", "VMS")}
	tag, arch := "-", "-"

	if m := version.GetMessages(); len(m) > 0 {
		tag, arch = m[0].GetVersion().GetTag(), m[0].GetVersion().GetArch()
	}

	hostnames, hostErr := listAll[network.HostnameStatusSpec, network.HostnameStatusExtension](ctx, s)
	hostname := "-"

	for _, r := range hostnames {
		hostname = r.TypedSpec().Hostname
	}

	extensions, extErr := listAll[runtime.ExtensionStatusSpec, runtime.ExtensionStatusExtension](ctx, s)
	libvirtd, health := "missing", Bad

	if extErr != nil {
		libvirtd, health = "?", Pending
	}

	for _, r := range extensions {
		if r.TypedSpec().Metadata.Name == "libvirtd" {
			libvirtd, health = r.TypedSpec().Metadata.Version, OK
		}
	}

	cpus, cpuErr := listAll[hardware.ProcessorSpec, hardware.ProcessorExtension](ctx, s)

	var cores, threads uint32

	for _, r := range cpus {
		cores += r.TypedSpec().CoreCount
		threads += r.TypedSpec().ThreadCount
	}

	used, total := Num("-", -1), Num("-", -1)

	memory, memErr := s.Client.Memory(ctx)
	if m := memory.GetMessages(); len(m) > 0 {
		info := m[0].GetMeminfo()
		total = Size(info.GetMemtotal() * 1024)
		used = Size((info.GetMemtotal() - min(info.GetMemavailable(), info.GetMemtotal())) * 1024)
	}

	statuses, vmErr := listAll[hypervisor.VirtualMachineStatusSpec, hypervisor.VirtualMachineStatusExtension](ctx, s)
	running := 0

	for _, r := range statuses {
		if r.TypedSpec().PowerState.String() == "running" {
			running++
		}
	}

	vms := Num(fmt.Sprintf("%d/%d running", running, len(statuses)), float64(len(statuses)))
	if vmErr != nil {
		vms = Num("-", -1)
	}

	t.Rows = []Row{{Node: node, ID: node, Parent: node, Health: health, Cells: []Cell{
		Text(node), Text(hostname), Text(tag), Text(arch), Text(libvirtd), Count(cores), Count(threads), used, total, vms,
	}}}

	return t, partial(map[string]error{
		"hostname": hostErr, "extensions": extErr, "processors": cpuErr, "memory": memErr, "VMs": vmErr,
	})
}

func fetchContexts(_ context.Context, s *talos.Session, _ string) (Table, error) {
	t := Table{Columns: columns("NAME", "CURRENT", "ENDPOINTS", "NODES")}

	for _, c := range s.Contexts() {
		current := ""
		if c.Current {
			current = "*"
		}

		t.Rows = append(t.Rows, Row{ID: c.Name, Parent: c.Name, Cells: []Cell{
			Text(c.Name), Text(current), Text(strings.Join(c.Endpoints, ", ")), Text(dash(strings.Join(c.Nodes, ", "))),
		}})
	}

	return t, nil
}

func fetchDefinitions(ctx context.Context, s *talos.Session, node string) (Table, error) {
	defs, err := s.Definitions(ctx, node)
	if err != nil {
		return Table{}, err
	}

	t := Table{Columns: columns("TYPE", "NAMESPACE", "ALIASES", "SENSITIVE")}

	for _, rd := range defs {
		spec := rd.TypedSpec()

		sensitive := ""
		if spec.Sensitivity == meta.Sensitive {
			sensitive = "yes"
		}

		t.Rows = append(t.Rows, Row{Node: node, ID: rd.Metadata().ID(), Parent: rd.Metadata().ID(), Refs: refOf(rd), Cells: []Cell{
			Text(rd.Metadata().ID()), Text(spec.DefaultNamespace), Text(strings.Join(spec.AllAliases, " ")), Text(sensitive),
		}})
	}

	return t, nil
}

// GenericView lists any resource type with the columns its definition asks for.
func GenericView(rd *meta.ResourceDefinition) View {
	spec := rd.TypedSpec()
	name, _, _ := strings.Cut(rd.Metadata().ID(), ".")

	return View{
		Name: name, Help: spec.Type,
		Fetch: func(ctx context.Context, s *talos.Session, node string) (Table, error) {
			items, err := s.List(ctx, node, rd)
			if err != nil {
				return Table{}, err
			}

			sort.Slice(items, func(i, j int) bool { return items[i].Metadata().ID() < items[j].Metadata().ID() })

			t := Table{Columns: columns("ID")}
			paths := make([]*jsonpath.JSONPath, 0, len(spec.PrintColumns))

			for _, c := range spec.PrintColumns {
				p := jsonpath.New(c.Name).AllowMissingKeys(true)
				if err := p.Parse(c.JSONPath); err != nil {
					return Table{}, fmt.Errorf("column %s: %w", c.Name, err)
				}

				paths = append(paths, p)
				t.Columns = append(t.Columns, Column{Name: strings.ToUpper(Clean(c.Name))})
			}

			t.Columns = append(t.Columns, columns(">VERSION", ">AGE")...)

			for _, r := range items {
				obj, err := plain(r)
				if err != nil {
					return Table{}, fmt.Errorf("%s: %w", r.Metadata().ID(), err)
				}

				row := Row{Node: node, ID: r.Metadata().ID(), Refs: refOf(r), Cells: []Cell{Text(r.Metadata().ID())}}

				for _, p := range paths {
					var buf bytes.Buffer
					if err := p.Execute(&buf, obj); err != nil {
						buf.Reset()
						buf.WriteString("?")
					}

					row.Cells = append(row.Cells, Text(buf.String()))
				}

				row.Cells = append(row.Cells, Count(r.Metadata().Version().Value()), Since(r.Metadata().Created()))
				t.Rows = append(t.Rows, row)
			}

			return t, nil
		},
	}
}

// plain converts the spec of a resource to maps, lists and scalars.
func plain(r resource.Resource) (any, error) {
	raw, err := yaml.Marshal(r.Spec())
	if err != nil {
		return nil, err
	}

	var out any

	err = yaml.Unmarshal(raw, &out)

	return out, err
}
