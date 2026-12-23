package profile

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

// refuseBlockNeverStore refuses the key neverStore on each provider block and on
// each rotator block. No open reads the key yet, so a consumer would store an output
// that its author marked. The key is refused with each value, also with false.
func (d *Document) refuseBlockNeverStore() error {
	for _, group := range []string{topProviders, topRotators} {
		blocks := mapGet(d.root, group)
		if blocks == nil || blocks.Kind != yaml.MappingNode {
			continue
		}

		for i := 0; i < len(blocks.Content); i += pairSize {
			name, block := blocks.Content[i].Value, blocks.Content[i+1]

			if mapGet(block, blockNever) != nil {
				return fmt.Errorf("%w: %s.%s.%s is not supported on this block yet: remove the key",
					ErrInvalid, group, blockName(name), blockNever)
			}
		}
	}

	return nil
}
