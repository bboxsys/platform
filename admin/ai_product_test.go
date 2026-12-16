package admin

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/bboxsys/platform/ai"
)

// TestTheAssistantNamesTheProduct checks which product the assistants'
// default prompts name: AIOptions.Product, else the host's branding name,
// else ai.DefaultProduct, and that the All assistant names the same.
func TestTheAssistantNamesTheProduct(t *testing.T) {
	plain := &AdminServer{branding: Branding{Name: defaultBrandingName}}
	assert.Equal(t, ai.DefaultProduct, plain.aiProduct(AIOptions{}))
	assert.Equal(t, "Acme", plain.aiProduct(AIOptions{Product: "Acme"}))

	branded := &AdminServer{branding: Branding{Name: "Brian"}}
	assert.Equal(t, "Brian", branded.aiProduct(AIOptions{}))
	assert.Equal(t, "Acme", branded.aiProduct(AIOptions{Product: " Acme "}))

	assert.Contains(t, AllSystemFor("Brian"), `You are the "All" assistant of this Brian control plane:`)
	assert.Equal(t, AllSystem, AllSystemFor(""))
	assert.NotContains(t, AllSystemFor("Brian"), "{product}")
}
