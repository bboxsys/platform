package installation

import (
	"context"
	"net/http"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
)

// JoinOptions configure Join.
type JoinOptions struct {
	Process  string
	AdminURL string
	Client   *http.Client
	// One of the two. File: a paired host's, read at each try. TokenFile:
	// a ServiceAccount token, read at each try.
	File, TokenFile string
	Log             *logger.Logger
}

// Join gets the ServiceConfiguration of this process. It tries until it has
// it or ctx ends: 2 s, then twice as long each time up to 30 s. A file that
// is not there yet is a try that failed.
func Join(ctx context.Context, o JoinOptions) (*client.ServiceConfiguration, error) {
	return nil, errNotBuilt
}

// Pair spends a token and writes the file (0600, atomically).
func Pair(ctx context.Context, token, hostname, file string, c *http.Client) (*client.ServiceConfiguration, error) {
	return nil, errNotBuilt
}
