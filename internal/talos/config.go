package talos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config"
	configdoc "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	hvconfig "github.com/siderolabs/talos/pkg/machinery/config/types/hypervisor"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
)

// machineConfig reads the active machine config of a node. Talos only serves it to admins.
func (s *Session) machineConfig(ctx context.Context, node string) (config.Provider, error) {
	mc, err := safe.StateGetByID[*configres.MachineConfig](OnNode(ctx, node), s.State(), configres.ActiveID)
	if err != nil {
		return nil, fmt.Errorf("read the machine config: %w", err)
	}

	return mc.Provider(), nil
}

// vmDocument finds the VirtualMachineConfig document of a VM.
func vmDocument(cfg config.Provider, vm string) (configdoc.Document, error) {
	for _, doc := range cfg.Documents() {
		if named, ok := doc.(configdoc.NamedDocument); ok && doc.Kind() == hvconfig.VirtualMachineConfigKind && named.Name() == vm {
			return doc, nil
		}
	}

	return nil, fmt.Errorf("%s is not in the machine config", vm)
}

// SaveVMConfig writes the config document of a VM to a new file in dir and returns its path.
//
// The file can be applied again with "talosctl patch machineconfig". It includes cloud-init secrets,
// so only the owner can read it.
func (s *Session) SaveVMConfig(ctx context.Context, node, vm, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cfg, err := s.machineConfig(ctx, node)
	if err != nil {
		return "", err
	}

	doc, err := vmDocument(cfg, vm)
	if err != nil {
		return "", err
	}

	c, err := container.New(doc)
	if err != nil {
		return "", err
	}

	data, err := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return "", err
	}

	return writeNew(dir, vm, ".yaml", strings.NewReader(string(data)))
}

// DeleteVM removes a VM from the machine config of a node, which makes Talos turn it off and remove it.
//
// Talos keeps the disk files in their storage pool.
func (s *Session) DeleteVM(ctx context.Context, node, vm string) error {
	return s.deleteVM(ctx, node, vm, false)
}

func (s *Session) deleteVM(ctx context.Context, node, vm string, dryRun bool) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cfg, err := s.machineConfig(ctx, node)
	if err != nil {
		return err
	}

	data, err := withoutVM(cfg, vm)
	if err != nil {
		return err
	}

	// Removing a VM never needs a reboot, so have Talos refuse rather than restart every other VM.
	_, err = s.Client.ApplyConfiguration(OnNode(ctx, node), &machine.ApplyConfigurationRequest{
		Data:   data,
		Mode:   machine.ApplyConfigurationRequest_NO_REBOOT,
		DryRun: dryRun,
	})

	return err
}

// withoutVM returns the machine config without the document of one VM.
func withoutVM(cfg config.Provider, vm string) ([]byte, error) {
	if _, err := vmDocument(cfg, vm); err != nil {
		return nil, err
	}

	raw, err := yaml.Marshal(map[string]string{
		"apiVersion": "v1alpha1", "kind": hvconfig.VirtualMachineConfigKind, "name": vm, "$patch": "delete",
	})
	if err != nil {
		return nil, err
	}

	patch, err := configpatcher.LoadPatch(raw)
	if err != nil {
		return nil, err
	}

	out, err := configpatcher.Apply(configpatcher.WithConfig(cfg), []configpatcher.Patch{patch})
	if err != nil {
		return nil, err
	}

	// The whole config is replaced on the node, so make sure that exactly one document is gone.
	next, err := out.Config()
	if err != nil {
		return nil, err
	}

	if _, err = vmDocument(next, vm); err == nil || len(next.Documents()) != len(cfg.Documents())-1 {
		return nil, errors.New("removing the VM would change other parts of the machine config; nothing was changed")
	}

	return out.Bytes()
}

// safeName rejects names that would choose a directory: they come from the node.
func safeName(name string) error {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return fmt.Errorf("unsafe VM name %q", name)
	}

	return nil
}

// writeNew copies r to a new file for a VM in dir and returns its path.
//
// It never overwrites a file, only the owner can read the result, and a failed copy leaves nothing behind.
func writeNew(dir, vm, ext string, r io.Reader) (string, error) {
	if err := safeName(vm); err != nil {
		return "", err
	}

	path := filepath.Join(dir, vm+"-"+time.Now().Format("20060102-150405.000")+ext)

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}

	n, err := io.Copy(f, r)
	if err == nil && n == 0 {
		err = errors.New("the node returned no data")
	}

	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(path) //nolint:errcheck

		return "", err
	}

	return path, nil
}
