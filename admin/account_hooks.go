package admin

import "sync"

// accountHooks are what a host asked to be told of the accounts made and
// deleted while it runs.
type accountHooks struct {
	mu       sync.Mutex
	onCreate []func(accountID, accountName string)
	onDelete []func(accountID string)
}

// OnAccountCreated has f called, in the goroutine that made the account,
// for every account created from now on. It is for a service in the admin's
// process that keeps its own list of trusted accounts (a queue server's
// Auth, a product service's): without it the service refuses a tenant made
// after its start until the next restart. A service in another process
// follows tenant.notify.created instead. f must not block.
func (adminServer *AdminServer) OnAccountCreated(f func(accountID, accountName string)) {
	if f == nil {
		return
	}
	adminServer.accountHooks.mu.Lock()
	defer adminServer.accountHooks.mu.Unlock()
	adminServer.accountHooks.onCreate = append(adminServer.accountHooks.onCreate, f)
}

// OnAccountDeleted has f called for every account deleted from now on, so
// a service in the process stops trusting it at once. f must not block.
func (adminServer *AdminServer) OnAccountDeleted(f func(accountID string)) {
	if f == nil {
		return
	}
	adminServer.accountHooks.mu.Lock()
	defer adminServer.accountHooks.mu.Unlock()
	adminServer.accountHooks.onDelete = append(adminServer.accountHooks.onDelete, f)
}

func (h *accountHooks) created(accountID, accountName string) {
	h.mu.Lock()
	fs := append(make([]func(string, string), 0, len(h.onCreate)), h.onCreate...)
	h.mu.Unlock()
	for _, f := range fs {
		f(accountID, accountName)
	}
}

func (h *accountHooks) deleted(accountID string) {
	h.mu.Lock()
	fs := append(make([]func(string), 0, len(h.onDelete)), h.onDelete...)
	h.mu.Unlock()
	for _, f := range fs {
		f(accountID)
	}
}
