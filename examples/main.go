package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/soockee/go-record"
)

type AppConfig struct {
	CaptureDevice string
	OutputDevice  string
	Period        time.Duration
	ASIODriver    string
	ASIOFrames    int
}

func main() {
	h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	slog.SetDefault(slog.New(h))

	period := flag.Duration("exclusive", 0, "exclusive mode period such as 8ms: lower latency, but other apps cannot use the devices")
	asio := flag.Int("asio", 0, "ASIO buffer size in frames such as 64: lowest latency, ignores -exclusive")
	flag.Parse()

	config := AppConfig{
		CaptureDevice: "Analogue 1 + 2 (Focusrite USB Audio)",
		OutputDevice:  "Speakers (Focusrite USB Audio)",
		Period:        *period,
		ASIODriver:    "Focusrite USB ASIO",
		ASIOFrames:    *asio,
		// CaptureDevice: "Microphone (Yeti Stereo Microphone)",
	}

	ctx, cancel := setupSignalHandling()
	defer cancel()
	if config.ASIOFrames != 0 {
		if err := record.PassthroughASIO(config.ASIODriver, config.ASIOFrames, nil, ctx); err != nil {
			slog.Error("ASIO passthrough", slog.Any("error", err))
			os.Exit(1)
		}
		return
	}
	runTasks(ctx, cancel, config)
}

func runTasks(ctx context.Context, cancel context.CancelFunc, config AppConfig) {
	audiostream := record.NewAudioStream()

	tasks := []struct {
		Name string
		Task func(context.Context) error
	}{
		{"Audio Capture Stream", func(ctx context.Context) error {
			return record.Capture(audiostream, config.CaptureDevice, config.Period, ctx)
		}},
		{"Audio Rendering", func(ctx context.Context) error {
			return record.Render(audiostream, config.OutputDevice, config.Period, ctx)
		}},
	}

	var wg sync.WaitGroup

	for _, task := range tasks {
		wg.Add(1)
		go func(taskName string, taskFunc func(context.Context) error) {
			defer wg.Done()
			if err := taskFunc(ctx); err != nil {
				slog.Error("Task Event", slog.String("task", taskName), slog.Any("msg", err))
				cancel()
			} else {
				slog.Info("Task completed successfully", slog.String("task", taskName))
			}
		}(task.Name, task.Task)
	}

	wg.Wait()
}

func setupSignalHandling() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())

	// Catch OS signals like Ctrl+C
	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, os.Interrupt)

	go func() {
		<-signalChan
		slog.Info("SIGINT received, shutting down...")
		cancel()
	}()

	return ctx, cancel
}
