package natsapi_test

import "github.com/nats-io/nkeys"

// A logger and a usage Recorder publish only through a publisher that has a
// public key, and the collectors refuse a subject without one (v0.40.0).
// The tests' captures therefore carry a key, made for the test run.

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

func (p *logLinePublisher) PublicKey() string { return testCaptureKey }

func (l *lines) PublicKey() string { return testCaptureKey }
