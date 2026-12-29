package installation

// Usage is a usage.Publisher over POST /api/v1/ai/usage/records.
type Usage struct {
	o         ClientOptions
	publicKey string
}

// NewUsage is a usage.Publisher over that route. An error keeps the
// record in the recorder's outbox, which sends it again; a 400 is logged
// once and is no error.
func NewUsage(o ClientOptions, publicKey string) *Usage { return &Usage{o: o, publicKey: publicKey} }

// PublicKey is the key the records are sent as.
func (u *Usage) PublicKey() string { return u.publicKey }

// PublishRaw sends one record on its subject.
func (u *Usage) PublishRaw(subject string, data []byte) error { return errNotBuilt }
