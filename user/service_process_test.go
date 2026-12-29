package user

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestAServiceProcessPublishesNoMoreThanItsLists: the lists the host names
// for a service of another process are what its JWT has, with its own inbox,
// log and usage subjects. A publish list that is given and empty is no
// default, and no subject takes in the inboxes of others.
func TestAServiceProcessPublishesNoMoreThanItsLists(t *testing.T) {
	const key = "UKEY"
	inbox := AgentInboxPrefix(key) + ".>"
	own := OwnPublishSubjects(key)

	p := ServiceProcessPermissions(nil, key, "library")
	assert.ElementsMatch(t, ServiceFilePermissions(nil, key, "library").PublishAllow, p.PublishAllow)
	assert.ElementsMatch(t, []string{inbox, "api.library.>", "$SRV.>"}, p.SubscribeAllow)

	for name, lists := range map[string]*NATSPermissions{
		"empty":             {},
		"a subscribe list":  {SubscribeAllow: []string{"library.in"}},
		"a deny list alone": {PublishDeny: []string{"library.secret"}},
	} {
		p = ServiceProcessPermissions(lists, key, "library")
		assert.ElementsMatch(t, own, p.PublishAllow, name)
		assert.Contains(t, p.SubscribeAllow, inbox, name)
		assert.Equal(t, lists.PublishDeny, p.PublishDeny, name)
	}

	given := &NATSPermissions{
		PublishAllow:   []string{"library.changed"},
		SubscribeAllow: []string{"library.in", "_INBOX.>", "_INBOX.UOTHER.>", ">", "*.>", "> group", "api.library.>"},
	}
	p = ServiceProcessPermissions(given, key, "library")
	assert.Equal(t, []string{"library.changed"}, p.PublishAllow)
	assert.ElementsMatch(t, []string{inbox, "library.in", "api.library.>"}, p.SubscribeAllow)
	assert.Len(t, given.SubscribeAllow, 7, "the lists it was given are not changed")
}
