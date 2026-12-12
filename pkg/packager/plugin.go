package packager

import (
	"fmt"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

func validateMetadata(m *config.PluginMeta, portable bool) error {
	var missing []string

	if strings.TrimSpace(m.ID) == "" {
		missing = append(missing, "id")
	}
	if strings.TrimSpace(m.Version) == "" {
		missing = append(missing, "version")
	}
	// SDK-authored theme packs need no code plugin catalog metadata.
	if !portable {
		if m.Name == "" {
			missing = append(missing, "name")
		}
		if m.Description == "" {
			missing = append(missing, "description")
		}
		if m.Repository == "" {
			missing = append(missing, "repository")
		}
		if m.Website == "" {
			missing = append(missing, "website")
		}
		if len(m.Maintainers) == 0 {
			missing = append(missing, "maintainers")
		}
		if len(m.Capabilities) == 0 {
			missing = append(missing, "capabilities")
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("plugin.yaml is missing required fields: %v", missing)
	}
	if err := m.Validate(); err != nil {
		return fmt.Errorf("plugin.yaml: %w", err)
	}
	return validateVisuals(m)
}
