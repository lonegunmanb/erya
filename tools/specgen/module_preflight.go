package specgen

import (
	"fmt"
	"strings"
)

type moduleOutputDecl struct {
	name   string
	source string
}

// PreflightModuleNames rejects empty, duplicate, and case-folded colliding TLA
// module output names across all discovered actor and compose contracts.
func PreflightModuleNames(specs, composes []string) error {
	seen := make(map[string]moduleOutputDecl, len(specs)+len(composes))
	register := func(name, source string) error {
		name = strings.TrimSpace(name)
		if name == "" {
			return fmt.Errorf("%s declares an empty TLA module name", source)
		}
		key := strings.ToLower(name)
		if previous, exists := seen[key]; exists {
			return fmt.Errorf(
				"duplicate TLA module output name %q (conflicts with %q when compared case-insensitively) declared by %s and %s",
				name, previous.name, previous.source, source)
		}
		seen[key] = moduleOutputDecl{name: name, source: source}
		return nil
	}
	for _, spec := range specs {
		ir, err := loadValidatedMemberSpecCached(spec)
		if err != nil {
			return fmt.Errorf("preflight actor spec %s: %w", spec, err)
		}
		if err := register(ir.SpecName, spec); err != nil {
			return err
		}
	}
	for _, compose := range composes {
		ir, err := LoadAndValidateCompose(compose)
		if err != nil {
			return fmt.Errorf("preflight compose spec %s: %w", compose, err)
		}
		if err := register(ir.Name, compose); err != nil {
			return err
		}
	}
	return nil
}
