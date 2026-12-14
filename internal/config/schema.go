// Package config parses, resolves, and validates kura YAML v1 configuration files.
package config

import (
	"fmt"
	"slices"

	"go.yaml.in/yaml/v3"
)

// CurrentVersion is the only configuration schema version supported by this release.
const CurrentVersion = 1

// SymlinkMode controls how symlinks encountered in backup sources are handled.
type SymlinkMode string

const (
	// SymlinkPreserve recreates symlinks verbatim at the backup destination.
	SymlinkPreserve SymlinkMode = "preserve"
	// SymlinkFollow dereferences symlinks and backs up their target files or directories.
	SymlinkFollow SymlinkMode = "follow"
)

// IsValid reports whether m is a supported SymlinkMode value.
func (m SymlinkMode) IsValid() bool {
	return m == SymlinkPreserve || m == SymlinkFollow
}

// StrictBool decodes strictly from YAML 1.2 boolean scalars (true/false) and
// rejects YAML 1.1 aliases such as yes/no/on/off or non-boolean scalars.
type StrictBool bool

// UnmarshalYAML decodes a strict YAML 1.2 boolean scalar.
func (b *StrictBool) UnmarshalYAML(value *yaml.Node) error {
	value = unwrapAlias(value)
	if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!bool" {
		return fmt.Errorf("line %d, column %d: must be a boolean (true or false)", value.Line, value.Column)
	}
	switch value.Value {
	case "true", "True", "TRUE":
		*b = true
		return nil
	case "false", "False", "FALSE":
		*b = false
		return nil
	default:
		return fmt.Errorf("line %d, column %d: must be a boolean (true or false), got %q", value.Line, value.Column, value.Value)
	}
}

// DefaultMacOSExcludes returns a fresh slice of standard macOS metadata glob
// patterns excluded when use_default_excludes is enabled.
func DefaultMacOSExcludes() []string {
	return []string{
		"**/.DS_Store",
		"**/._*",
		"**/.Spotlight-V100",
		"**/.Trashes",
		"**/.fseventsd",
	}
}

// RawConfig represents the top-level YAML configuration document.
type RawConfig struct {
	Version  int                      `yaml:"version"`
	Defaults DefaultsConfig           `yaml:"defaults"`
	Profiles map[string]ProfileConfig `yaml:"profiles"`
}

// DefaultsConfig defines shared defaults inherited by profiles.
type DefaultsConfig struct {
	Destination        string      `yaml:"destination"`
	MirrorPaths        *bool       `yaml:"mirror_paths"`
	Symlinks           SymlinkMode `yaml:"symlinks"`
	UseDefaultExcludes *bool       `yaml:"use_default_excludes"`
	DeleteExtraneous   *StrictBool `yaml:"delete_extraneous"`
	Exclude            []string    `yaml:"exclude"`
	Sources            SourceList  `yaml:"sources"`
}

// ProfileConfig defines a named backup profile and its optional overrides.
type ProfileConfig struct {
	Destination        string      `yaml:"destination"`
	MirrorPaths        *bool       `yaml:"mirror_paths"`
	Symlinks           SymlinkMode `yaml:"symlinks"`
	UseDefaultExcludes *bool       `yaml:"use_default_excludes"`
	InheritDefaults    *bool       `yaml:"inherit_defaults"`
	DeleteExtraneous   *StrictBool `yaml:"delete_extraneous"`
	Exclude            []string    `yaml:"exclude"`
	Sources            SourceList  `yaml:"sources"`
}

// SourceList is a slice of SourceEntry values whose custom YAML unmarshaler
// preserves null elements (such as an accidental unquoted `~`) so they are
// explicitly rejected rather than silently skipped by yaml.v3.
type SourceList []SourceEntry

// UnmarshalYAML decodes a YAML sequence of SourceEntry items without dropping
// null elements.
func (l *SourceList) UnmarshalYAML(value *yaml.Node) error {
	value = unwrapAlias(value)
	if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
		*l = nil
		return nil
	}
	if value.Kind != yaml.SequenceNode {
		return fmt.Errorf("line %d, column %d: sources must be a sequence", value.Line, value.Column)
	}

	entries := make(SourceList, 0, len(value.Content))
	for _, elem := range value.Content {
		var entry SourceEntry
		if err := entry.UnmarshalYAML(elem); err != nil {
			return err
		}
		entries = append(entries, entry)
	}
	*l = entries
	return nil
}

// SourceEntry represents a source item in YAML, decoded from either a plain
// path string or a mapping with path, dest, exclude, and delete_extraneous fields.
type SourceEntry struct {
	Path             string      `yaml:"path"`
	Dest             string      `yaml:"dest"`
	Exclude          []string    `yaml:"exclude"`
	DeleteExtraneous *StrictBool `yaml:"delete_extraneous"`
}

// UnmarshalYAML decodes a SourceEntry from either a YAML string scalar or a
// strict mapping, rejecting unknown keys and invalid types with line/column info.
func (s *SourceEntry) UnmarshalYAML(value *yaml.Node) error {
	value = unwrapAlias(value)

	switch value.Kind {
	case yaml.ScalarNode:
		if value.Tag != "!!str" {
			return fmt.Errorf("line %d, column %d: source entry must be a string path, got %s", value.Line, value.Column, value.Tag)
		}
		*s = SourceEntry{Path: value.Value}
		return nil

	case yaml.MappingNode:
		return s.unmarshalMapping(value)

	default:
		return fmt.Errorf("line %d, column %d: source entry must be a string path or mapping", value.Line, value.Column)
	}
}

func (s *SourceEntry) unmarshalMapping(value *yaml.Node) error {
	seen := make(map[string]struct{}, 4)
	var parsed SourceEntry

	for i := 0; i+1 < len(value.Content); i += 2 {
		keyNode := unwrapAlias(value.Content[i])
		valNode := unwrapAlias(value.Content[i+1])

		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return fmt.Errorf("line %d, column %d: source entry key must be a string", keyNode.Line, keyNode.Column)
		}
		key := keyNode.Value
		if _, exists := seen[key]; exists {
			return fmt.Errorf("line %d, column %d: duplicate field %q in source entry", keyNode.Line, keyNode.Column, key)
		}
		seen[key] = struct{}{}

		switch key {
		case "path":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return fmt.Errorf("line %d, column %d: source entry \"path\" must be a string", valNode.Line, valNode.Column)
			}
			parsed.Path = valNode.Value

		case "dest":
			if valNode.Kind == yaml.ScalarNode && valNode.Tag == "!!null" {
				parsed.Dest = ""
				continue
			}
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return fmt.Errorf("line %d, column %d: source entry \"dest\" must be a string", valNode.Line, valNode.Column)
			}
			parsed.Dest = valNode.Value

		case "exclude":
			excludes, err := decodeStringSequence(valNode, "exclude")
			if err != nil {
				return err
			}
			parsed.Exclude = excludes

		case "delete_extraneous":
			if valNode.Kind == yaml.ScalarNode && valNode.ShortTag() == "!!null" {
				parsed.DeleteExtraneous = nil
				continue
			}
			var val StrictBool
			if err := val.UnmarshalYAML(valNode); err != nil {
				return fmt.Errorf("line %d, column %d: source entry \"delete_extraneous\" must be a boolean", valNode.Line, valNode.Column)
			}
			parsed.DeleteExtraneous = &val

		default:
			return fmt.Errorf("line %d, column %d: unknown field %q in source entry", keyNode.Line, keyNode.Column, key)
		}
	}

	*s = parsed
	return nil
}

func decodeStringSequence(node *yaml.Node, field string) ([]string, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("line %d, column %d: source entry %q must be a sequence of strings", node.Line, node.Column, field)
	}
	out := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		elem := unwrapAlias(item)
		if elem.Kind != yaml.ScalarNode || elem.Tag != "!!str" {
			return nil, fmt.Errorf("line %d, column %d: %s item must be a string", elem.Line, elem.Column, field)
		}
		out = append(out, elem.Value)
	}
	return out, nil
}

func unwrapAlias(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// ResolvedConfig holds the fully validated and expanded kura configuration.
type ResolvedConfig struct {
	Version    int
	ConfigPath string
	HomeDir    string
	Profiles   map[string]*ResolvedProfile
}

// ProfileNames returns all configured profile names in sorted order.
func (c *ResolvedConfig) ProfileNames() []string {
	if c == nil || len(c.Profiles) == 0 {
		return nil
	}
	names := make([]string, 0, len(c.Profiles))
	for name := range c.Profiles {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// ResolvedProfile holds resolved settings, excludes, and sources for one profile.
type ResolvedProfile struct {
	Name               string
	Destination        string
	MirrorPaths        bool
	Symlinks           SymlinkMode
	UseDefaultExcludes bool
	InheritDefaults    bool
	DeleteExtraneous   bool
	Excludes           []string
	Sources            []ResolvedSource
}

// ResolvedSource represents one validated source entry and its resolved target path.
type ResolvedSource struct {
	RawPath          string
	SourcePath       string
	DestPath         string
	ExplicitDest     string
	Excludes         []string
	DeleteExtraneous bool
	FromDefaults     bool
}

// Error represents a configuration parsing, schema, path, or collision error
// (mapped to CLI exit code 2).
type Error struct {
	Path string
	Err  error
}

// Error returns a formatted configuration error message.
func (e *Error) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("config %q: %v", e.Path, e.Err)
	}
	return fmt.Sprintf("config: %v", e.Err)
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error {
	return e.Err
}
