package talos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/resource/meta"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/resources/hypervisor"
)

// Ref points at one resource on one node.
type Ref struct {
	Namespace string
	Type      string
	ID        string
}

// Definitions lists the resource types a node knows, sorted by ID.
func (s *Session) Definitions(ctx context.Context, node string) ([]*meta.ResourceDefinition, error) {
	list, err := safe.StateListAll[*meta.ResourceDefinition](OnNode(ctx, node), s.State())
	if err != nil {
		return nil, err
	}

	var out []*meta.ResourceDefinition

	for rd := range list.All() {
		out = append(out, rd)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Metadata().ID() < out[j].Metadata().ID() })

	return out, nil
}

// Resolve finds a resource type by ID or alias, as "talosctl get" does.
func (s *Session) Resolve(ctx context.Context, node, name string) (*meta.ResourceDefinition, error) {
	var ns resource.Namespace

	return s.Client.ResolveResourceKind(OnNode(ctx, node), &ns, name)
}

// List lists all resources of a type without needing its Go type.
func (s *Session) List(ctx context.Context, node string, rd *meta.ResourceDefinition) ([]resource.Resource, error) {
	spec := rd.TypedSpec()

	list, err := s.State().List(OnNode(ctx, node),
		resource.NewMetadata(spec.DefaultNamespace, spec.Type, "", resource.VersionUndefined),
		state.WithListUnmarshalOptions(state.WithSkipProtobufUnmarshal()),
	)

	return list.Items, err
}

// mask replaces values that are hidden until the user asks for them.
const mask = "<hidden, press x to show>"

// vmSecrets are the keys of hypervisor resources that can hold credentials.
var vmSecrets = map[string]bool{"userData": true, "metaData": true, "networkConfig": true}

// YAML renders resources as YAML documents. Resources that do not exist are skipped.
//
// Values of sensitive resources are masked unless reveal is set. masked reports whether any were.
func (s *Session) YAML(ctx context.Context, node string, refs []Ref, reveal bool) (out string, masked bool, err error) {
	var docs []string

	sensitive := map[string]bool{}

	for _, ref := range refs {
		var r resource.Resource

		r, err = s.State().Get(OnNode(ctx, node),
			resource.NewMetadata(ref.Namespace, ref.Type, ref.ID, resource.VersionUndefined),
			state.WithGetUnmarshalOptions(state.WithSkipProtobufUnmarshal()),
		)
		if state.IsNotFoundError(err) || status.Code(err) == codes.NotFound {
			continue
		}

		if err != nil {
			return "", false, fmt.Errorf("%s: %s", ref.Type, Explain(err))
		}

		hide, known := sensitive[ref.Type]
		if !known {
			// When the definition cannot be read, assume the worst and hide the values.
			hide = true

			rd, rdErr := safe.StateGetByID[*meta.ResourceDefinition](OnNode(ctx, node), s.State(), strings.ToLower(ref.Type))
			if rdErr == nil {
				hide = rd.TypedSpec().Sensitivity == meta.Sensitive
			}

			sensitive[ref.Type] = hide
		}

		doc, hidden, encErr := encode(r, ref, hide && !reveal)
		if encErr != nil {
			return "", false, encErr
		}

		masked = masked || hidden

		docs = append(docs, doc)
	}

	if len(docs) == 0 {
		return "", false, errors.New("the resource no longer exists")
	}

	return strings.Join(docs, "---\n"), masked, nil
}

func encode(r resource.Resource, ref Ref, hide bool) (string, bool, error) {
	obj, err := resource.MarshalYAML(r)
	if err != nil {
		return "", false, err
	}

	raw, err := yaml.Marshal(obj)
	if err != nil {
		return "", false, err
	}

	var doc yaml.Node
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		return "", false, err
	}

	hidden := false

	if hide && len(doc.Content) > 0 {
		if spec := child(doc.Content[0], "spec"); spec != nil {
			// The secret fields of a VM are known. For any other sensitive type, hide every value.
			var keys map[string]bool
			if ref.Type == hypervisor.VirtualMachineSpecType || ref.Type == hypervisor.CloudInitSpecType {
				keys = vmSecrets
			}

			hidden = maskNode(spec, keys)
		}
	}

	var buf bytes.Buffer

	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)

	if err = enc.Encode(&doc); err != nil {
		return "", false, err
	}

	return buf.String(), hidden, enc.Close()
}

func child(n *yaml.Node, key string) *yaml.Node {
	for i := 0; n.Kind == yaml.MappingNode && i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}

	return nil
}

// maskNode hides the values under the given keys, or every value when keys is nil.
func maskNode(n *yaml.Node, keys map[string]bool) bool {
	hidden := false

	switch n.Kind {
	case yaml.ScalarNode:
		if keys == nil && n.Value != "" {
			*n = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: mask}
			hidden = true
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if keys[n.Content[i].Value] {
				hidden = maskNode(n.Content[i+1], nil) || hidden
			} else {
				hidden = maskNode(n.Content[i+1], keys) || hidden
			}
		}
	default:
		for _, c := range n.Content {
			hidden = maskNode(c, keys) || hidden
		}
	}

	return hidden
}

// Image is a file in a content library.
type Image struct {
	Digest string
	Names  []string
	Size   uint64
}

// Images lists the contents of a content library.
func (s *Session) Images(ctx context.Context, node, library string) ([]Image, error) {
	stream, err := s.Client.ContentLibraryService().List(OnNode(ctx, node),
		&machine.ContentLibraryServiceListRequest{LibraryId: library})
	if err != nil {
		return nil, err
	}

	var out []Image

	for {
		item, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}

		if err != nil {
			return out, err
		}

		out = append(out, Image{Digest: item.GetSha256(), Names: item.GetNames(), Size: item.GetSize()})
	}
}

func isCancel(err error) bool {
	return errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled
}
