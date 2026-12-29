package source

import (
	"context"

	"github.com/motoki317/agtlog/internal/model"
)

type Source interface {
	Agent() model.AgentKind
	Roots() []string
	CacheFingerprint() string
	FingerprintContext(context.Context, string) (string, error)
	Discover(context.Context) ([]model.Log, error)
	ParseContext(context.Context, string) (*model.Session, error)
	Reprice(*model.Session)
}

// Discovery workers and follow batches share one prepared graph per pass.
type discoveryContextPreparer interface {
	PrepareDiscoveryContext(context.Context) (context.Context, error)
}

type resumableContextParser interface {
	Source
	ParseResumableContext(context.Context, string, any) (*model.Session, any, error)
}

type partContextParser interface {
	// memory carries decoded parts to the next parse of path, before the slower
	// load. It can be nil. A nil store leaves the parts that load reads outdated.
	ParseWithPartsContext(ctx context.Context, path string, report func(string, error), memory map[string]any, load func(string) ([]byte, bool), store func(string, any)) (*model.Session, error)
}
