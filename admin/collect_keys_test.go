package admin

// The collector refuses a log subject without the publisher's key, and a
// logger publishes only through a publisher that has one (v0.40.0). The
// tests' log captures therefore carry a made-up key.

const testCaptureKey = "UATESTCAPTUREKEYMADEUPFORTHEADMINTESTS"

func (c *logCapture) PublicKey() string { return testCaptureKey }

func (p *accessLinePublisher) PublicKey() string { return testCaptureKey }
