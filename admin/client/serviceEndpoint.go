package client

import (
	"errors"
	"fmt"
)

var (
	ENDPOINT_KINDS = []string{
		"login_service",
		"admin_service",
		"proxy_service",
		"messenger_service",
		"blackbox_service",
		"media_service",
		"queue_service",
		"controller_service",
		"host_service",
		"comms_service",
		"model_gateway",
		"proxy",
		// The ways an agent outside the cluster reaches the control plane
		// (docs/AGENT_PAIRING_AND_SECRETS.md): NATS behind a TLS
		// passthrough, NATS over WebSocket, the admin API over HTTPS.
		"agent_nats",
		"agent_websocket",
		"agent_https",
		// The URLs a node dials for its leaf link (docs/NODES.md): TLS
		// first behind a passthrough, or WebSocket.
		"node_leaf",
		"node_leaf_websocket",
	}
)

func EndpointKinds() []string {
	return ENDPOINT_KINDS
}

func InKind(kind string) bool {
	for _, k := range ENDPOINT_KINDS {
		if kind == k {
			return true
		}
	}
	return false
}

type EndpointHealth struct {
}

type ServiceEndpoint struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
	// Audience is set for a service that is to be sent tokens made for it
	// and no others (audience.go): the name to ask POST service-tokens for.
	Audience  string         `json:"audience,omitempty"`
	Health    EndpointHealth `json:"health"`
	ProxyHost string         `json:"proxy_host,omitempty"`
	ProxyPort int            `json:"proxy_port,omitempty"`
}

func NewServiceEndpoint(kind string, url string) ServiceEndpoint {
	var serviceEndpoint ServiceEndpoint
	serviceEndpoint.Kind = kind
	serviceEndpoint.URL = url
	return serviceEndpoint
}

type ServiceEndpoints []ServiceEndpoint

func (serviceEndpoints *ServiceEndpoints) AddEndpoint(kind string, url string) error {
	var endpoint ServiceEndpoint
	if InKind(kind) {
		endpoint.Kind = kind
		endpoint.URL = url
		*serviceEndpoints = append(*serviceEndpoints, endpoint)
		return nil
	}
	return errors.New(fmt.Sprintf("kind not recognized: %s", kind))
}

func (serviceEndpoints *ServiceEndpoints) ByKind(kind string) *[]ServiceEndpoint {
	endpoints := make([]ServiceEndpoint, 0)
	for _, endpoint := range *serviceEndpoints {
		if endpoint.Kind == kind {
			endpoints = append(endpoints, endpoint)
		}
	}
	return &endpoints
}
