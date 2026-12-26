package admin

import "github.com/bboxsys/platform/ai/instance"

// AIHostOptions returns o with what an assistant of the host's own must
// share with the admin's assistant, for a product that runs an
// ai/instance beside it (a service assistant): the admin's model gateway,
// when StartAI was given one (the same RemoteGateway or ModelGateway, with
// the same Accounts), the admin's budgets and whether they are required
// (instance.Options.Budgets, BudgetsRequired). Fields the admin has
// nothing for are left as o has them. It is called after StartAI; before
// it, or when StartAI failed, it returns o unchanged.
//
// When the admin's budget store could not be opened there are no budgets
// to share: Budgets is left as o has it, and BudgetsRequired is set unless
// AIOptions.BudgetsOptional is, so an assistant without budgets of its own
// refuses its runs as the admin's does.
//
// The gateway and the budgets are the admin's and end with it: the host
// closes its own instance before the admin server.
func (adminServer *AdminServer) AIHostOptions(o instance.Options) instance.Options {
	inst, opts := adminServer.aiStarted()
	if inst == nil {
		return o
	}
	if opts.ModelGateway != nil {
		var mg instance.ModelGateway
		if opts.RemoteGateway != nil {
			mg = *opts.RemoteGateway.ModelGateway()
			mg.Accounts = opts.ModelGateway.Accounts
		} else {
			mg = *opts.ModelGateway // its Token is filled in by StartAI
		}
		o.ModelGateway = &mg
	}
	if opts.budgets != nil {
		o.Budgets, o.BudgetsRequired = opts.budgets, !opts.BudgetsOptional
	} else if !opts.BudgetsOptional {
		o.BudgetsRequired = true
	}
	return o
}
