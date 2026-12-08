package natsapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
)

// discoveryVerbs are the nats micro discovery verbs a served connection
// answers.
var discoveryVerbs = []micro.Verb{micro.PingVerb, micro.InfoVerb, micro.StatsVerb}

// serveDiscovery subscribes the micro discovery subjects for one served
// connection: $SRV.{VERB}, $SRV.{VERB}.{service} and
// $SRV.{VERB}.{service}.{id} for PING, INFO and STATS. The answers are
// micro's own documents. natsapi answers them itself rather than through
// micro.AddService so that, like every other reply, they go only to an
// inbox (ValidInbox).
func (s *Service) serveDiscovery(sv *served) error {
	for _, verb := range discoveryVerbs {
		v := verb
		for _, args := range [][2]string{{"", ""}, {s.o.Service, ""}, {s.o.Service, sv.id}} {
			subject, err := micro.ControlSubject(v, args[0], args[1])
			if err != nil {
				return err
			}
			sub, err := sv.nc.Subscribe(subject, func(msg *nats.Msg) {
				s.discover(sv, v, msg)
			})
			if err != nil {
				return err
			}
			sv.subs = append(sv.subs, sub)
		}
	}
	return nil
}

// discover answers one discovery request. A request whose reply subject is
// not an inbox is dropped, with the same request line as an API request.
func (s *Service) discover(sv *served, verb micro.Verb, msg *nats.Msg) {
	start := time.Now()
	if !ValidInbox(msg.Reply) {
		s.log(sv, msg.Subject, "", http.StatusBadRequest, start, "reply")
		return
	}
	var answer any
	switch verb {
	case micro.PingVerb:
		answer = micro.Ping{ServiceIdentity: s.identity(sv), Type: micro.PingResponseType}
	case micro.InfoVerb:
		answer = s.info(sv)
	case micro.StatsVerb:
		answer = s.stats(sv)
	default:
		return
	}
	data, err := json.Marshal(answer)
	if err != nil {
		return
	}
	_ = sv.nc.Publish(msg.Reply, data)
}

func (s *Service) identity(sv *served) micro.ServiceIdentity {
	return micro.ServiceIdentity{
		Name:    s.o.Service,
		ID:      sv.id,
		Version: s.o.Version,
		Metadata: map[string]string{
			"transport": "http",
			"account":   sv.accountID,
		},
	}
}

func (s *Service) info(sv *served) micro.Info {
	endpoints := make([]micro.EndpointInfo, 0, len(sv.stats))
	for _, st := range sv.stats {
		endpoints = append(endpoints, micro.EndpointInfo{
			Name:       st.Name,
			Subject:    st.Subject,
			QueueGroup: st.QueueGroup,
		})
	}
	return micro.Info{
		ServiceIdentity: s.identity(sv),
		Type:            micro.InfoResponseType,
		Description:     s.o.Description,
		Endpoints:       endpoints,
	}
}

func (s *Service) stats(sv *served) micro.Stats {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	endpoints := make([]*micro.EndpointStats, 0, len(sv.stats))
	for _, st := range sv.stats {
		c := *st
		endpoints = append(endpoints, &c)
	}
	return micro.Stats{
		ServiceIdentity: s.identity(sv),
		Type:            micro.StatsResponseType,
		Started:         sv.started,
		Endpoints:       endpoints,
	}
}

// count adds one request to an endpoint's statistics. failed means the
// answer could not be published.
func (sv *served) count(st *micro.EndpointStats, start time.Time, failed bool) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	st.NumRequests++
	st.ProcessingTime += time.Since(start)
	st.AverageProcessingTime = st.ProcessingTime / time.Duration(st.NumRequests)
	if failed {
		st.NumErrors++
		st.LastError = "publish"
	}
}

// stop drains the connection's endpoint and discovery subscriptions. A
// closed connection has nothing left to drain.
func (sv *served) stop() error {
	var first error
	for _, sub := range sv.subs {
		if err := sub.Drain(); err != nil && !errors.Is(err, nats.ErrConnectionClosed) && first == nil {
			first = err
		}
	}
	sv.subs = nil
	return first
}
