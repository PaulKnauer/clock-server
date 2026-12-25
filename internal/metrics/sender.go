package metrics

import (
	"context"
	"time"

	"github.com/paul/clock-server/internal/application"
	"github.com/paul/clock-server/internal/domain"
)

// instrumentedSender records the duration and outcome of each send through one adapter.
type instrumentedSender struct {
	next    application.ClockCommandSender
	adapter string
	metrics *Metrics
}

// InstrumentSender wraps next so that every Send is recorded under the given adapter label.
// Retries inside next count as a single send.
func (m *Metrics) InstrumentSender(adapter string, next application.ClockCommandSender) application.ClockCommandSender {
	return &instrumentedSender{next: next, adapter: adapter, metrics: m}
}

// Send forwards the command and returns the wrapped sender's error unchanged.
func (s *instrumentedSender) Send(ctx context.Context, cmd domain.ClockCommand) error {
	start := time.Now()
	err := s.next.Send(ctx, cmd)
	s.metrics.DispatchDuration.WithLabelValues(s.adapter).Observe(time.Since(start).Seconds())
	if err != nil {
		s.metrics.DispatchErrorsTotal.WithLabelValues(s.adapter).Inc()
	}
	return err
}
