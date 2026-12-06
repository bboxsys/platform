# Embedded NATS Server

`controller` runs a NATS server inside the hosting process. It trusts the
operator JWT the admin server issued and fetches account JWTs from the admin
server's `/jwt/v1/accounts/` URL. Clients connect over TLS with a user JWT.

```go
ctrl := controller.NewController(controller.ControllerConfig{
    Application, Port, MonitorPort, OperatorJWT, SystemAccountID,
    ResolverURL, ResolverServerName, KeyFile, CertFile, CAFile,
    JetStream, StoreDir, JetStreamMaxMemory, JetStreamMaxStore, JetStreamDomain,
})
ctrl.Start()   // blocks until the server takes connections
defer ctrl.Close()
```

`NewController` and `Start` exit the process on error.

## Signals

The server runs with `NoSigs`. It does not handle SIGINT or SIGTERM, so the
hosting process must catch them and call `Close` in its own order. Before
this, the server exited the process as soon as its own shutdown was done.

## JetStream

JetStream is off unless `JetStream` is true. Then:

| Field | Config key | Default |
|-------|------------|---------|
| `StoreDir` | `controller.store_dir` | Required here; `cmd/admin` uses `{app.root_path}/jetstream` |
| `JetStreamMaxMemory` | `controller.jetstream_max_memory` | 0: three quarters of system memory |
| `JetStreamMaxStore` | `controller.jetstream_max_store` | 0: the disk space available |
| `JetStreamDomain` | `controller.jetstream_domain` | Empty: the default domain |

The limits are bytes over all streams together. Streams live in
`{StoreDir}/jetstream` and survive a restart on the same directory.

An account uses JetStream only when its JWT carries JetStream limits. The
admin issues every account with them, except SYS, where NATS refuses
JetStream. An account stored before that is signed again when the admin
starts, and the admin's collectors push the new JWT to a controller that is
already running.
