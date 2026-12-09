package admin

import "github.com/nats-io/nkeys"

// The collector refuses a log subject without the publisher's key, and a
// logger publishes only through a publisher that has one (v0.40.0). The
// tests' log captures therefore carry a key, made for the test run.

var testCaptureKey = func() string {
	kp, err := nkeys.CreateUser()
	if err != nil {
		panic(err)
	}
	pk, err := kp.PublicKey()
	if err != nil {
		panic(err)
	}
	return pk
}()

func (c *logCapture) PublicKey() string { return testCaptureKey }

func (p *accessLinePublisher) PublicKey() string { return testCaptureKey }
