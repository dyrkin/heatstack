package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"heatstack/internal/config"
	"heatstack/internal/heating"
	"heatstack/internal/mqtt"
	"heatstack/internal/state"
)

func main() {
	cfgPath := flag.String("config", "configs/config.yaml", "path to the YAML configuration")
	dryRun := flag.Bool("dry-run", false, "log relay decisions without sending relay commands")
	validateConfig := flag.Bool("validate-config", false, "validate the configuration and exit without connecting to MQTT")
	timeScale := flag.Float64("time-scale", 1, "run the control clock this many times faster (testing only)")
	debug := flag.Bool("debug", false, "enable debug logging")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("load config", "err", err)
		os.Exit(1)
	}

	if *validateConfig {
		log.Info("configuration valid", "path", *cfgPath, "zones", len(cfg.Zones))
		return
	}

	statusTopic := cfg.MQTT.BaseTopic + "/status"
	mq := mqtt.New(mqtt.Options{
		Broker: cfg.MQTT.Broker, Username: cfg.MQTT.Username, Password: cfg.MQTT.Password,
		ClientID: cfg.MQTT.ClientID, WillTopic: statusTopic, WillPayload: "offline",
	}, log)

	ctrl, err := heating.NewController(cfg, mq, state.New(cfg.StatePath), log, *dryRun)
	if err != nil {
		log.Error("create controller", "err", err)
		os.Exit(1)
	}
	if *timeScale > 1 {
		log.Warn("accelerated clock enabled", "scale", *timeScale)
		ctrl.SetClock(heating.ScaledClock(*timeScale), *timeScale)
	}
	ctrl.Setup()
	mq.Connect()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Info("heatstack started", "zones", len(cfg.Zones), "dry_run", *dryRun)
	ctrl.Run(ctx)
	mq.Close(statusTopic, "offline")
	log.Info("stopped")
}
