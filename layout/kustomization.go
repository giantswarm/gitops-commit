package layout

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// errNoMapping: a kustomization.yaml that is not a mapping document cannot
// take an entry.
var errNoMapping = errors.New("not a YAML mapping")

// resourcesKey is the kustomization key that lists the files and
// directories it builds.
const resourcesKey = "resources"

// basesKey is the deprecated kustomization key whose entries Kustomize still
// builds as resources.
const basesKey = "bases"

// newKustomization is the head of a kustomization.yaml the plan creates.
const newKustomization = "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n"

// Resources is the resources list of a kustomization.yaml, as Kustomize
// reads it: the last resources key where the file repeats it. nil content,
// an empty file and a file without the list have none.
func Resources(raw []byte) ([]string, error) {
	return listOf(raw, resourcesKey)
}

// listOf is the list under key of a kustomization.yaml, the last key where the
// file repeats it, with YAML aliases resolved as Kustomize resolves them;
// nil content, an empty file and a file without the key have none.
func listOf(raw []byte, key string) ([]string, error) {
	_, m, err := mapping(raw)
	if err != nil {
		return nil, err
	}
	seq := resolved(valueOf(m, key))
	if seq == nil || seq.Tag == "!!null" {
		return nil, nil
	}
	if seq.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s is not a list", key)
	}
	var out []string
	for _, n := range seq.Content {
		n = resolved(n)
		if n.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s holds an entry that is not a string", key)
		}
		out = append(out, n.Value)
	}
	return out, nil
}

// WithResources is the kustomization.yaml with its resources list replaced
// by resources, every other key and comment kept — an entry that stays keeps
// its node and so its comments; a new file for nil content. Where the file
// repeats the resources key, the last one, which Kustomize reads, is
// replaced and the others stay as they are.
func WithResources(raw []byte, resources []string) ([]byte, error) {
	return withList(raw, resourcesKey, resources)
}

// withList is the kustomization.yaml with the list under key replaced by
// entries, as WithResources does for the resources key.
func withList(raw []byte, key string, entries []string) ([]byte, error) {
	if raw == nil {
		raw = []byte(newKustomization)
	}
	doc, m, err := mapping(raw)
	if err != nil {
		return nil, err
	}
	// An alias as the value is replaced, not the list it names: that list
	// may be another key's.
	old := valueOf(m, key)
	kept := map[string]*yaml.Node{}
	if old != nil && old.Kind == yaml.SequenceNode {
		for _, n := range old.Content {
			kept[resolved(n).Value] = n
		}
	}
	list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, r := range entries {
		n, ok := kept[r]
		if !ok {
			n = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r}
		}
		list.Content = append(list.Content, n)
	}
	if old == nil {
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, list)
	} else {
		if old.Kind == yaml.SequenceNode {
			list.Style = old.Style
		}
		list.HeadComment, list.LineComment, list.FootComment = old.HeadComment, old.LineComment, old.FootComment
		*old = *list
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// mapping parses raw as one YAML document whose root is a mapping; an empty
// file (nothing, blank lines or comments alone) is an empty mapping.
func mapping(raw []byte) (*yaml.Node, *yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	if doc.Kind == 0 || doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 && doc.Content[0].Tag == "!!null" {
		// The comments of an empty file stay at its head.
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: comments(raw)}
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{m}}, m, nil
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errNoMapping
	}
	return &doc, doc.Content[0], nil
}

// valueOf is the value node of the mapping's key, nil when the key is
// absent. Where the mapping repeats the key it is the last one: Kustomize
// reads that one.
func valueOf(m *yaml.Node, key string) *yaml.Node {
	var value *yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			value = m.Content[i+1]
		}
	}
	return value
}

// resolved is the node a YAML alias names, the node itself otherwise.
func resolved(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

// comments is the text of raw when it holds comments and blank lines only,
// else nothing.
func comments(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	for line := range strings.Lines(text) {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "#") {
			return ""
		}
	}
	return text
}
