package talos

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/talos/pkg/machinery/api/common"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/resources/hypervisor"
)

func memState(t *testing.T) state.State {
	t.Helper()

	return state.WrapCore(inmem.NewState())
}

// fakeHV echoes VNC data and records power requests.
type fakeHV struct {
	machine.UnimplementedHypervisorServiceServer
	calls chan string
	image []byte
}

func node(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)

	return strings.Join(md.Get("node"), ",")
}

func (f *fakeHV) Start(ctx context.Context, r *machine.VirtualMachineStartRequest) (*machine.VirtualMachineStartResponse, error) {
	f.calls <- "start " + r.GetName() + " @" + node(ctx)

	return &machine.VirtualMachineStartResponse{}, nil
}

func (f *fakeHV) Stop(ctx context.Context, r *machine.VirtualMachineStopRequest) (*machine.VirtualMachineStopResponse, error) {
	verb := "stop "
	if r.GetForce() {
		verb = "force "
	}

	f.calls <- verb + r.GetName() + " @" + node(ctx)

	return &machine.VirtualMachineStopResponse{}, nil
}

func (f *fakeHV) Reboot(ctx context.Context, r *machine.VirtualMachineRebootRequest) (*machine.VirtualMachineRebootResponse, error) {
	if r.GetForce() {
		return nil, status.Error(codes.InvalidArgument, "unexpected force")
	}

	f.calls <- "reboot " + r.GetName() + " @" + node(ctx)

	return &machine.VirtualMachineRebootResponse{}, nil
}

func (f *fakeHV) Screenshot(_ *machine.VirtualMachineScreenshotRequest, s grpc.ServerStreamingServer[common.Data]) error {
	for chunk := range slices.Chunk(f.image, 3) {
		if err := s.Send(&common.Data{Bytes: chunk}); err != nil {
			return err
		}
	}

	return nil
}

func (f *fakeHV) VNCStream(s grpc.BidiStreamingServer[machine.VNCRequest, machine.VNCResponse]) error {
	first, err := s.Recv()
	if err != nil {
		return err
	}

	if name := first.GetAttach().GetName(); name != "web" {
		return status.Errorf(codes.NotFound, "no VM %q", name)
	}

	for {
		req, err := s.Recv()
		if err != nil {
			return nil
		}

		if err = s.Send(&machine.VNCResponse{Data: append([]byte("echo:"), req.GetData()...)}); err != nil {
			return err
		}
	}
}

func fakeSession(t *testing.T, hv *fakeHV) *Session {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	srv := grpc.NewServer()
	machine.RegisterHypervisorServiceServer(srv, hv)

	go srv.Serve(ln) //nolint:errcheck

	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { conn.Close(); srv.Stop() })

	return &Session{Client: &client.Client{HypervisorClient: machine.NewHypervisorServiceClient(conn)}}
}

func TestPower(t *testing.T) {
	hv := &fakeHV{calls: make(chan string, 1)}
	s := fakeSession(t, hv)

	for action, want := range map[PowerAction]string{
		Start: "start web @n1", Stop: "stop web @n1", ForceStop: "force web @n1", Reboot: "reboot web @n1",
	} {
		if err := s.Power(t.Context(), "n1", "web", action); err != nil {
			t.Fatalf("%s: %v", action, err)
		}

		if got := <-hv.calls; got != want {
			t.Errorf("%s: got %q, want %q", action, got, want)
		}
	}
}

func TestVNC(t *testing.T) {
	s := fakeSession(t, &fakeHV{})

	p, err := s.VNC(t.Context(), "n1", "web")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(p.Addr, "127.0.0.1:") {
		t.Fatalf("listens on %s, want loopback", p.Addr)
	}

	dial := func() net.Conn {
		c, err := net.Dial("tcp", p.Addr)
		if err != nil {
			t.Fatal(err)
		}

		c.SetDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck

		return c
	}
	talk := func(c net.Conn) {
		t.Helper()

		if _, err := c.Write([]byte("hi")); err != nil {
			t.Fatal(err)
		}

		buf := make([]byte, 7)
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "echo:hi" {
			t.Fatalf("got %q, %v", buf, err)
		}
	}

	first := dial()
	talk(first)

	// A second viewer is turned away while the first is connected.
	second := dial()
	if _, err := second.Read(make([]byte, 1)); err == nil {
		t.Error("a second viewer was accepted")
	}

	first.Close()

	deadline := time.Now().Add(5 * time.Second)

	for {
		connected, err := p.Status()
		if err != nil {
			t.Fatalf("hanging up is not an error: %v", err)
		}

		if !connected {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the viewer slot was not released")
		}

		time.Sleep(5 * time.Millisecond)
	}

	third := dial()
	talk(third)
	p.Close()

	if _, err := third.Read(make([]byte, 1)); err == nil {
		t.Error("Close left the viewer connected")
	}

	if _, err := net.Dial("tcp", p.Addr); err == nil {
		t.Error("Close left the port open")
	}
}

func TestVNCReportsNodeError(t *testing.T) {
	p, err := fakeSession(t, &fakeHV{}).VNC(t.Context(), "n1", "gone")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	c, err := net.Dial("tcp", p.Addr)
	if err != nil {
		t.Fatal(err)
	}

	c.SetDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck
	io.Copy(io.Discard, c)                         //nolint:errcheck

	for range 1000 {
		if _, err = p.Status(); err != nil {
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	if status.Code(err) != codes.NotFound {
		t.Errorf("got %v, want NotFound", err)
	}
}

func TestScreenshot(t *testing.T) {
	want := []byte("not really a png")
	s, dir := fakeSession(t, &fakeHV{image: want}), t.TempDir()

	path, err := s.Screenshot(t.Context(), "n1", "web", dir)
	if err != nil {
		t.Fatal(err)
	}

	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) || filepath.Dir(path) != dir {
		t.Errorf("%s holds %q", path, got)
	}

	for _, name := range []string{"../web", "a/b", "", "..", ".hidden"} {
		if _, err := s.Screenshot(t.Context(), "n1", name, dir); err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}

	empty := fakeSession(t, &fakeHV{})
	if _, err := empty.Screenshot(t.Context(), "n1", "web", dir); err == nil {
		t.Error("an empty image was accepted")
	}

	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Errorf("failed screenshots left files behind: %v", files)
	}
}

func TestConsoleCommand(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "talosctl"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", bin)

	s := &Session{ContextName: "lab", opts: Options{Talosconfig: "/cfg", Endpoints: []string{"e1", "e2"}}}

	cmd, err := s.ConsoleCommand("n1", "web")
	if err != nil {
		t.Fatal(err)
	}

	want := "hypervisor console --context lab --nodes n1 --talosconfig /cfg --endpoints e1,e2 -- web"
	if got := strings.Join(cmd.Args[1:], " "); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestYAMLHidesSecrets(t *testing.T) {
	st := memState(t)
	ctx := t.Context()

	vm := hypervisor.NewVirtualMachineSpec(hypervisor.NamespaceName, "web")
	vm.TypedSpec().Profile = "host"
	vm.TypedSpec().CloudInit = &hypervisor.VirtualMachineCloudInitSpec{Pool: "fast", UserData: "password: hunter2"}

	rd, err := meta.NewResourceDefinition(vm.ResourceDefinition())
	if err != nil {
		t.Fatal(err)
	}

	plain := hypervisor.NewVirtualMachineStatus(hypervisor.NamespaceName, "web")
	plain.TypedSpec().Error = "visible"

	for _, r := range []resource.Resource{vm, rd, plain} {
		if err := st.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	s := &Session{Client: &client.Client{COSI: st}}
	refs := []Ref{{hypervisor.NamespaceName, hypervisor.VirtualMachineSpecType, "web"}}

	out, masked, err := s.YAML(ctx, "n1", refs, false)
	if err != nil {
		t.Fatal(err)
	}

	if !masked || strings.Contains(out, "hunter2") {
		t.Errorf("the secret is visible:\n%s", out)
	}

	if !strings.Contains(out, "pool: fast") || !strings.Contains(out, "profile: host") {
		t.Errorf("harmless values are hidden:\n%s", out)
	}

	out, masked, err = s.YAML(ctx, "n1", refs, true)
	if err != nil || masked || !strings.Contains(out, "hunter2") {
		t.Errorf("reveal did not work: %v\n%s", err, out)
	}

	// The definition of the status type is not there, so nothing says that it is safe to show.
	out, masked, err = s.YAML(ctx, "n1", []Ref{{hypervisor.NamespaceName, hypervisor.VirtualMachineStatusType, "web"}}, false)
	if err != nil || !masked || strings.Contains(out, "visible") {
		t.Errorf("a type of unknown sensitivity is shown: %v\n%s", err, out)
	}
}

func TestConnect(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	if _, err := Connect(t.Context(), Options{Talosconfig: missing}); err == nil {
		t.Error("a missing talosconfig was accepted")
	}

	if _, err := os.Stat(missing); err == nil {
		t.Error("a missing talosconfig was created")
	}
}
