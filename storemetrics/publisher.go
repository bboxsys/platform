package storemetrics

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/store"
)

// StoreInfo identifies a store to collect metrics from.
type StoreInfo struct {
	Name  string       // e.g. "admin.db"
	Store *store.Store // underlying BadgerDB store
}

// Publisher periodically collects metrics from stores and publishes them via NATS.
type Publisher struct {
	service  string
	stores   []StoreInfo
	interval time.Duration
	client   *messenger.Client
	logger   *logger.Logger
	stopChan chan struct{}
	stop     sync.Once
	running  sync.WaitGroup
}

// NewPublisher creates a new metrics publisher.
func NewPublisher(service string, stores []StoreInfo, interval time.Duration, client *messenger.Client, l *logger.Logger) *Publisher {
	return &Publisher{
		service:  service,
		stores:   stores,
		interval: interval,
		client:   client,
		logger:   l,
		stopChan: make(chan struct{}),
	}
}

// Start begins periodic metrics collection and publishing.
func (p *Publisher) Start() {
	p.running.Add(1)
	go func() {
		defer p.running.Done()
		p.run()
	}()
}

// Stop ends the publisher and waits for a collection under way: once it has
// returned, no store is read any more and each may be closed. It may be
// called more than once.
func (p *Publisher) Stop() {
	p.stop.Do(func() { close(p.stopChan) })
	p.running.Wait()
}

func (p *Publisher) run() {
	// Collect immediately on start
	p.collectAndPublish()

	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			p.collectAndPublish()
		case <-p.stopChan:
			return
		}
	}
}

func (p *Publisher) collectAndPublish() {
	subject := NATSSubject(p.service)
	for _, si := range p.stores {
		select {
		case <-p.stopChan:
			return
		default:
		}
		metrics := si.Store.CollectMetrics()
		entry := NewStoreMetricsEntry(p.service, si.Name, metrics)
		data, err := json.Marshal(entry)
		if err != nil {
			p.logger.ErrorE().Str("service", p.service).Str("store", si.Name).Err(err).Msg("metrics publisher: error marshaling metrics")
			continue
		}
		if err := p.client.PublishRaw(subject, data); err != nil {
			p.logger.ErrorE().Str("service", p.service).Str("store", si.Name).Err(err).Msg("metrics publisher: error publishing metrics")
		}
	}
}
