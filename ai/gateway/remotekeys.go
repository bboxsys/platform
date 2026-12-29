package gateway

import (
	"context"
	"errors"
	"time"

	"github.com/bboxsys/platform/installation"
)

// errNotBuilt is what a function of this step answers until it is there.
var errNotBuilt = errors.New("gateway: not built yet")

// RemoteOptions are where the other service is and who asks it.
type RemoteOptions = installation.ClientOptions

// RemoteKeysOptions configure NewRemoteKeys.
type RemoteKeysOptions struct {
	RemoteOptions
	Now func() time.Time
}

// RemoteKeys is the KeyVault of a gateway in a process without the admin
// server.
type RemoteKeys struct{ o RemoteKeysOptions }

var _ KeyVault = (*RemoteKeys)(nil)

// NewRemoteKeys is a KeyVault over /api/v1/ai/upstream-keys, as an identity
// with gateway.keys.
func NewRemoteKeys(o RemoteKeysOptions) *RemoteKeys { return &RemoteKeys{o: o} }

// Key returns the API key stored under name.
func (k *RemoteKeys) Key(ctx context.Context, name string) (string, error) { return "", errNotBuilt }

// Import stores value under name.
func (k *RemoteKeys) Import(ctx context.Context, name, value string) error { return errNotBuilt }
