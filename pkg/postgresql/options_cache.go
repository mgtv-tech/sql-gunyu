package postgresql

import pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"

// WithMetadataCacheConfig freezes retention and optional cleanup policy. Nil
// restores bounded defaults without a background sweeper.
func WithMetadataCacheConfig(config *pgdb.MetadataCacheConfig) Option {
	return func(options *agentOptions) {
		options.metadataCache = nil
		if config != nil {
			copy := *config
			options.metadataCache = &copy
		}
	}
}
