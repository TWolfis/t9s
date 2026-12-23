package talos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/common"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/constants"
)

// PowerAction is a power operation on a virtual machine.
type PowerAction int

// Power actions.
const (
	Start PowerAction = iota
	Stop
	ForceStop
	Reboot
)

func (a PowerAction) String() string {
	return [...]string{"start", "stop", "force stop", "reboot"}[a]
}

// Power requests a power operation. The node answers before the VM has changed state.
func (s *Session) Power(ctx context.Context, node, vm string, action PowerAction) error {
	ctx, cancel := context.WithTimeout(OnNode(ctx, node), 30*time.Second)
	defer cancel()

	hv := s.Client.HypervisorService()

	var err error

	switch action {
	case Start:
		_, err = hv.Start(ctx, &machine.VirtualMachineStartRequest{Name: vm})
	case Stop, ForceStop:
		_, err = hv.Stop(ctx, &machine.VirtualMachineStopRequest{Name: vm, Force: action == ForceStop})
	case Reboot:
		_, err = hv.Reboot(ctx, &machine.VirtualMachineRebootRequest{Name: vm})
	default:
		err = fmt.Errorf("unknown power action %d", action)
	}

	return err
}

// Logs copies the serial log of a VM to w and follows it until ctx is cancelled.
func (s *Session) Logs(ctx context.Context, node, vm string, tail int32, w io.Writer) error {
	stream, err := s.Client.LogsWithKind(OnNode(ctx, node), constants.SystemContainerdNamespace,
		common.ContainerDriver_CONTAINERD, vm, true, tail, machine.LogKind_LOG_KIND_VM)
	if err != nil {
		return err
	}

	r, err := client.ReadStream(stream)
	if err != nil {
		return err
	}
	defer r.Close() //nolint:errcheck

	_, err = io.Copy(w, r)

	return err
}

// Screenshot saves the display of a VM as a new PNG file in dir and returns its path.
func (s *Session) Screenshot(ctx context.Context, node, vm, dir string) (path string, err error) {
	ctx, cancel := context.WithTimeout(OnNode(ctx, node), time.Minute)
	defer cancel()

	// The name comes from the node, so do not let it choose a directory.
	if vm == "" || vm != filepath.Base(vm) || strings.HasPrefix(vm, ".") {
		return "", fmt.Errorf("unsafe VM name %q", vm)
	}

	stream, err := s.Client.HypervisorService().Screenshot(ctx, &machine.VirtualMachineScreenshotRequest{Name: vm})
	if err != nil {
		return "", err
	}

	r, err := client.ReadStream(stream)
	if err != nil {
		return "", err
	}
	defer r.Close() //nolint:errcheck

	path = filepath.Join(dir, vm+"-"+time.Now().Format("20060102-150405.000")+".png")

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}

	n, err := io.Copy(f, r)
	if err == nil && n == 0 {
		err = errors.New("the node returned an empty image")
	}

	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(path) //nolint:errcheck

		return "", err
	}

	return path, nil
}

// ConsoleCommand builds the talosctl command that attaches to the serial console of a VM.
//
// The console needs exclusive use of the terminal, so it runs outside the UI, the way k9s runs kubectl.
func (s *Session) ConsoleCommand(node, vm string) (*exec.Cmd, error) {
	bin, err := exec.LookPath("talosctl")
	if err != nil {
		return nil, errors.New("the serial console needs talosctl v1.15 or later in your PATH")
	}

	args := []string{"hypervisor", "console", "--context", s.ContextName, "--nodes", node}

	if s.opts.Talosconfig != "" {
		args = append(args, "--talosconfig", s.opts.Talosconfig)
	}

	if len(s.opts.Endpoints) > 0 {
		args = append(args, "--endpoints", strings.Join(s.opts.Endpoints, ","))
	}

	return exec.Command(bin, append(args, "--", vm)...), nil
}
