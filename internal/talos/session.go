// Package talos wraps the Talos API client with the operations the UI needs.
package talos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/cosi-project/runtime/pkg/state"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
)

// Options selects the cluster to talk to. Empty fields fall back to the talosconfig.
type Options struct {
	Talosconfig string
	Context     string
	Nodes       []string
	Endpoints   []string
}

// Session is a connection to the Talos API through one talosconfig context.
//
// It is immutable after Connect, so it can be shared between goroutines.
type Session struct {
	Client      *client.Client
	ContextName string
	Endpoints   []string
	Nodes       []string

	config *clientconfig.Config
	opts   Options
	auth   string
}

// Connect opens the talosconfig and builds a client. It does not wait for a node to answer.
func Connect(ctx context.Context, opts Options) (*Session, error) {
	if opts.Talosconfig != "" {
		// config.Open creates a missing file; a mistyped path should be an error instead.
		if _, err := os.Stat(opts.Talosconfig); err != nil {
			return nil, fmt.Errorf("talosconfig: %w", err)
		}
	}

	cfg, err := clientconfig.Open(opts.Talosconfig)
	if err != nil {
		return nil, fmt.Errorf("open talosconfig: %w", err)
	}

	name := opts.Context
	if name == "" {
		name = cfg.Context
	}

	cc, ok := cfg.Contexts[name]
	if !ok || cc == nil {
		return nil, fmt.Errorf("context %q not found in the talosconfig", name)
	}

	clientOpts := []client.OptionFunc{
		client.WithConfig(cfg),
		client.WithContextName(name),
		client.WithDefaultGRPCDialOptions(),
	}

	endpoints := cc.Endpoints
	if len(opts.Endpoints) > 0 {
		endpoints = opts.Endpoints

		clientOpts = append(clientOpts, client.WithEndpoints(endpoints...))
	}

	c, err := client.New(ctx, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("create Talos client: %w", err)
	}

	s := &Session{
		Client:      c,
		ContextName: name,
		Endpoints:   endpoints,
		config:      cfg,
		opts:        opts,
		auth:        "mTLS",
	}

	if cc.Auth.SideroV1 != nil {
		s.auth = "SideroV1"
	}

	switch {
	case len(opts.Nodes) > 0:
		s.Nodes = slices.Clone(opts.Nodes)
	case len(cc.Nodes) > 0:
		s.Nodes = slices.Clone(cc.Nodes)
	case !s.Interactive():
		// A plain endpoint is itself a Talos node. An Omni endpoint is not.
		s.Nodes = slices.Clone(endpoints)
	}

	return s, nil
}

// Interactive reports whether authentication may print to the terminal or open a browser.
func (s *Session) Interactive() bool { return s.auth == "SideroV1" }

// Auth names the authentication method.
func (s *Session) Auth() string { return s.auth }

// Login makes one API call so that interactive authentication happens now.
func (s *Session) Login(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	if len(s.Nodes) > 0 {
		ctx = OnNode(ctx, s.Nodes[0])
	}

	_, err := s.Client.Version(ctx)

	// Only a rejected login matters here. Views report unreachable nodes themselves.
	if status.Code(err) == codes.Unauthenticated {
		return err
	}

	return nil
}

// Close releases the connection.
func (s *Session) Close() error { return s.Client.Close() }

// State is the COSI resource API of the node selected with OnNode.
func (s *Session) State() state.State { return s.Client.COSI } //nolint:staticcheck

// WithContext connects to another context of the same talosconfig.
func (s *Session) WithContext(ctx context.Context, name string) (*Session, error) {
	// Node and endpoint overrides belong to the context they were given for.
	return Connect(ctx, Options{Talosconfig: s.opts.Talosconfig, Context: name})
}

// ContextInfo describes a talosconfig context.
type ContextInfo struct {
	Name      string
	Endpoints []string
	Nodes     []string
	Current   bool
}

// Contexts lists the contexts of the talosconfig.
func (s *Session) Contexts() []ContextInfo {
	if s.config == nil {
		return nil
	}

	out := make([]ContextInfo, 0, len(s.config.Contexts))

	for name, c := range s.config.Contexts {
		if c == nil {
			continue
		}

		out = append(out, ContextInfo{Name: name, Endpoints: c.Endpoints, Nodes: c.Nodes, Current: name == s.ContextName})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

// OnNode routes API calls made with the returned context to node.
func OnNode(ctx context.Context, node string) context.Context {
	return client.WithNode(ctx, node)
}

// Explain turns an API error into a short message for the status line.
func Explain(err error) string {
	if err == nil {
		return ""
	}

	st, ok := status.FromError(err)
	if !ok {
		if errors.Is(err, context.DeadlineExceeded) {
			return "timed out"
		}

		return err.Error()
	}

	switch st.Code() {
	case codes.PermissionDenied:
		return "permission denied: this talosconfig does not have the required role (" + st.Message() + ")"
	case codes.DeadlineExceeded:
		return "timed out waiting for the node"
	case codes.Unimplemented:
		return "not supported by this node; Talos v1.15 or later is required"
	default:
		return st.Message()
	}
}
