// What a service of a process beside the admin server may do
// (docs/INSTALLATION.md). The host gives a capability in its configuration;
// the console shows it and has nothing that sets one.

const OPENS: Record<string, string> = {
  'identities.resolve': 'Asks whose a token or an API key is',
  'agents.manage': 'Applies and deletes managed agents and their gateway grants, in every account',
  'gateway.keys': "Reads and imports the keys of the model gateway's upstreams",
  'gateway.read': "Reads the model gateway's upstreams, aliases and spend",
}

// capabilityHint says what a capability opens; one the platform does not
// know is the product's own.
export function capabilityHint(capability: string): string {
  return Object.hasOwn(OPENS, capability) ? OPENS[capability]! : "The product's own"
}
