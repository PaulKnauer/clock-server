package metrics_test

import (
	"context"
	"errors"
	"testing"

	"github.com/paul/clock-server/internal/domain"
	"github.com/paul/clock-server/internal/metrics"
)

type stubSender struct {
	err  error
	cmds []domain.ClockCommand
}

func (s *stubSender) Send(_ context.Context, cmd domain.ClockCommand) error {
	s.cmds = append(s.cmds, cmd)
	return s.err
}

func TestInstrumentSenderRecordsEachSend(t *testing.T) {
	m := metrics.NewMetrics()
	sendErr := errors.New("broker down")
	ok, failing := &stubSender{}, &stubSender{err: sendErr}
	cmd := domain.SetBrightnessCommand{DeviceID: "clock-1", Level: 20}

	if err := m.InstrumentSender("rest", ok).Send(context.Background(), cmd); err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if err := m.InstrumentSender("mqtt", failing).Send(context.Background(), cmd); err != sendErr {
		t.Fatalf("expected the adapter's error unchanged, got %v", err)
	}
	for name, s := range map[string]*stubSender{"rest": ok, "mqtt": failing} {
		if len(s.cmds) != 1 || s.cmds[0] != cmd {
			t.Errorf("%s sender got %v, want exactly the original command", name, s.cmds)
		}
	}

	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	durations, failures := map[string]uint64{}, map[string]float64{}
	for _, mf := range families {
		for _, metric := range mf.GetMetric() {
			adapter := metric.GetLabel()[0].GetValue()
			switch mf.GetName() {
			case "clock_dispatch_duration_seconds":
				durations[adapter] = metric.GetHistogram().GetSampleCount()
			case "clock_dispatch_errors_total":
				failures[adapter] = metric.GetCounter().GetValue()
			}
		}
	}
	if durations["rest"] != 1 || durations["mqtt"] != 1 {
		t.Errorf("duration counts = %v, want one per adapter", durations)
	}
	if failures["rest"] != 0 || failures["mqtt"] != 1 {
		t.Errorf("error counts = %v, want only mqtt 1", failures)
	}
}
