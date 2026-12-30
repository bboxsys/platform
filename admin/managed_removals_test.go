package admin

import (
	"bytes"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// removalsOf are the removals as account/name and generation.
func removalsOf(t *testing.T, list func() ([]ManagedAgentRemoval, error)) map[string]int64 {
	t.Helper()
	removals, err := list()
	require.NoError(t, err)
	require.NotNil(t, removals)
	out := map[string]int64{}
	for _, r := range removals {
		assert.False(t, r.RemovedAt.IsZero(), r.Name)
		out[r.AccountID+"/"+r.Name] = r.Generation
	}
	require.Len(t, out, len(removals))
	return out
}

// TestTheRemovalOfAManagedAgentIsKept: the generation a host removed an agent
// at outlives the agent and one made again under its name, only goes up, and
// is told in process and over the routes alike. A delete without a generation
// keeps none.
func TestTheRemovalOfAManagedAgentIsKept(t *testing.T) {
	f := newRemoteFixture(t)
	remote := installation.NewAgents(f.options(f.agents))
	for name, host := range map[string]interface {
		ApplyManagedAgent(ManagedAgent) (ManagedAgentState, error)
		DeleteManagedAgent(accountID, name string) error
		DeleteManagedAgentAt(accountID, name string, generation int64) error
		ManagedAgentRemovals() ([]ManagedAgentRemoval, error)
	}{"local": f.as, "remote": remote} {
		t.Run(name, func(t *testing.T) {
			apply := func(agent string) {
				t.Helper()
				_, err := host.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: agent, ManagedBy: "test", Kind: AgentKindHost})
				require.NoError(t, err)
			}
			mine, plain, never := f.tenant+"/"+name, name+"-plain", name+"-never"
			apply(name)
			apply(plain)
			require.NoError(t, host.DeleteManagedAgentAt(f.tenant, name, 4))
			require.NoError(t, host.DeleteManagedAgent(f.tenant, plain))
			_, err := f.as.st.GetAgentByName(f.tenant, name)
			require.ErrorIs(t, err, errAgentNotFound)
			got := removalsOf(t, host.ManagedAgentRemovals)
			assert.Equal(t, int64(4), got[mine])
			assert.NotContains(t, got, f.tenant+"/"+plain)

			apply(name)
			assert.Equal(t, int64(4), removalsOf(t, host.ManagedAgentRemovals)[mine], "an agent made again")
			require.NoError(t, host.DeleteManagedAgentAt(f.tenant, name, 3))
			assert.Equal(t, int64(4), removalsOf(t, host.ManagedAgentRemovals)[mine], "an older generation")
			require.NoError(t, host.DeleteManagedAgentAt(f.tenant, name, 9))
			require.NoError(t, host.DeleteManagedAgentAt(f.other, never, 1))
			got = removalsOf(t, host.ManagedAgentRemovals)
			assert.Equal(t, int64(9), got[mine], "of an agent that is not there")
			assert.Equal(t, int64(1), got[f.other+"/"+never], "of one that never was")
			assert.Equal(t, removalsOf(t, f.as.ManagedAgentRemovals), got)

			// Nothing is kept of what is no managed agent's.
			require.NoError(t, host.DeleteManagedAgentAt("ANOBODY", name, 1))
			assert.Error(t, host.DeleteManagedAgentAt(f.tenant, "No Name", 1))
			assert.Error(t, host.DeleteManagedAgentAt(f.tenant, never, 0))
			f.agentToken(t, f.tenant, name+"-unmanaged")
			assert.ErrorIs(t, host.DeleteManagedAgentAt(f.tenant, name+"-unmanaged", 1), ErrAgentNotManaged)
			assert.Equal(t, got, removalsOf(t, host.ManagedAgentRemovals))
		})
	}
	for _, generation := range []string{"", "0", "-1", "x", "1.5"} {
		r := f.do(t, f.agents.bearer, f.agents.account, "DELETE", "/api/v1/managed-agents/"+f.tenant+"/some?generation="+generation, nil)
		assert.Equal(t, http.StatusBadRequest, r.status, generation)
	}

	// A removal that does not read fails the list: it is no shorter one.
	require.NoError(t, f.as.st.PutScoped(f.other, managedRemovalPrefix, "broken", "not a record"))
	_, err := f.as.ManagedAgentRemovals()
	assert.Error(t, err)
	_, err = remote.ManagedAgentRemovals()
	assert.ErrorIs(t, err, installation.ErrUnavailable)

	// They go with their account.
	require.NoError(t, f.as.st.DeleteAccountData(f.other))
	assert.NotContains(t, removalsOf(t, f.as.ManagedAgentRemovals), f.other+"/local-never")
}

// TestTheRemovalsAreInABackup: a restored store has them, and the check of
// its sealed values finds nothing wrong with them.
func TestTheRemovalsAreInABackup(t *testing.T) {
	f := newVaultFixture(t)
	require.NoError(t, f.as.DeleteManagedAgentAt(f.tenant, "reader", 7))
	key, err := ReadSecretsKey(defaultSecretsKeyPath(f.as.st.Location))
	require.NoError(t, err)
	var backup bytes.Buffer
	require.NoError(t, f.as.st.Backup(&backup))
	restored, err := store.NewStore(&store.Options{Location: filepath.Join(t.TempDir(), "admin.db"), Application: "unit_testing", Component: "idp_store"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = restored.Close() })
	require.NoError(t, restored.Load(&backup))
	var kept ManagedAgentRemoval
	require.NoError(t, restored.GetScoped(f.tenant, managedRemovalPrefix, "reader", &kept))
	assert.Equal(t, int64(7), kept.Generation)
	report, err := VerifySealed(restored, key)
	require.NoError(t, err)
	assert.Zero(t, report.Clear()+report.Failed()+report.Unreadable)
}
