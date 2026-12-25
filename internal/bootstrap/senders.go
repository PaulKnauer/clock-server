package bootstrap

import (
	"fmt"

	"github.com/paul/clock-server/internal/adapters/composite"
	"github.com/paul/clock-server/internal/adapters/mqtt"
	"github.com/paul/clock-server/internal/adapters/rest"
	"github.com/paul/clock-server/internal/application"
	"github.com/paul/clock-server/internal/config"
)

// SenderWrapper decorates a sender; adapter is its name in ENABLED_SENDERS ("mqtt" or "rest").
type SenderWrapper func(adapter string, sender application.ClockCommandSender) application.ClockCommandSender

// BuildCompositeSender wires sender adapters based on configuration.
// Each adapter is passed through wrappers, in order, before joining the composite.
func BuildCompositeSender(cfg config.Config, wrappers ...SenderWrapper) (application.ClockCommandSender, []application.ReadinessChecker, func(), error) {
	senders := make([]application.ClockCommandSender, 0, len(cfg.EnabledSenders))
	checkers := make([]application.ReadinessChecker, 0, len(cfg.EnabledSenders))
	cleanup := func() {}

	for _, enabled := range cfg.EnabledSenders {
		switch enabled {
		case "mqtt":
			sender, err := mqtt.NewSender(cfg.MQTT)
			if err != nil {
				return nil, nil, cleanup, fmt.Errorf("build mqtt sender: %w", err)
			}
			senders = append(senders, wrapSender(enabled, sender, wrappers))
			checkers = append(checkers, sender)
			prevCleanup := cleanup
			cleanup = func() {
				sender.Close()
				prevCleanup()
			}
		case "rest":
			sender, err := rest.NewSender(cfg.REST)
			if err != nil {
				return nil, nil, cleanup, fmt.Errorf("build rest sender: %w", err)
			}
			senders = append(senders, wrapSender(enabled, sender, wrappers))
			checkers = append(checkers, sender)
		default:
			return nil, nil, cleanup, fmt.Errorf("unsupported sender %q", enabled)
		}
	}

	return composite.NewSender(senders...), checkers, cleanup, nil
}

func wrapSender(adapter string, sender application.ClockCommandSender, wrappers []SenderWrapper) application.ClockCommandSender {
	for _, wrap := range wrappers {
		sender = wrap(adapter, sender)
	}
	return sender
}
