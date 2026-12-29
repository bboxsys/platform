// Package installation is what a process of a product needs beside the one
// that hosts the admin server (docs/INSTALLATION.md): how it joins and gets
// its credentials, the sessions that renew them, whose a bearer is, and the
// clients of the routes a service identity may call by a capability.
//
// It imports the client half of the admin server (admin/client) and never
// the server itself. Every call goes through Send, which keeps the rules of
// a call between two services: HTTPS alone, no redirect followed, a bound on
// the time and on the answer, and silence read as silence.
package installation
