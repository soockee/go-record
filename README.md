# go-record

[![Go Reference](https://pkg.go.dev/badge/github.com/soockee/go-record.svg)](https://pkg.go.dev/github.com/soockee/go-record)
[![Build Status](https://github.com/soockee/go-record/actions/workflows/test.yml/badge.svg)](https://github.com/soockee/go-record/actions?query=workflow%3Atest)

A library to capture and render audio using WASAPI, with a low-latency ASIO passthrough.

- [go-record](#go-record)
  - [Overview](#overview)
  - [Example](#example)
  - [Latency](#latency)
  - [Platforms](#platforms)
  - [Prerequisite](#prerequisite)
    - [Windows](#windows)
  - [Usage](#usage)
    - [Capturing Audio](#capturing-audio)
    - [Rendering Audio](#rendering-audio)
    - [Listing Devices](#listing-devices)
    - [Finding a Device by Name](#finding-a-device-by-name)
  - [Functions](#functions)
    - [Capture](#capture)
    - [Render](#render)
    - [ListDevices](#listdevices)
    - [FindDeviceByName](#finddevicebyname)

## Overview

This project provides functionalities to capture and render audio using WASAPI. It includes functions to list audio devices, capture audio from a specified device, and render audio to a specified device.

## Requirements

- Go 1.27.3 (the module declares Go 1.27.0 and pins the Go 1.27.3 toolchain)
- Windows

## Example

The following is an example of a main function that captures and renders audio:

```go
package main

import (
    "context"
    "log/slog"
    "os"
    "os/signal"
    "sync"

    "github.com/soockee/go-record"
)

type AppConfig struct {
    CaptureDevice string
    OutputDevice  string
}

func main() {
    h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
        Level: slog.LevelInfo,
    })
    slog.SetDefault(slog.New(h))

    config := AppConfig{
        CaptureDevice: "Analogue 1 + 2 (Focusrite USB Audio)",
        OutputDevice:  "Speakers (Focusrite USB Audio)",
    }

    ctx, cancel := setupSignalHandling()
    defer cancel()
    runTasks(ctx, cancel, config)
}

func runTasks(ctx context.Context, cancel context.CancelFunc, config AppConfig) {
    audiostream := record.NewAudioStream()

    tasks := []struct {
        Name string
        Task func(context.Context) error
    }{
        {"Audio Capture Stream", func(ctx context.Context) error {
            return record.Capture(audiostream, config.CaptureDevice, 0, ctx)
        }},
        {"Audio Rendering", func(ctx context.Context) error {
            return record.Render(audiostream, config.OutputDevice, 0, ctx)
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
```

## Latency

`Capture` and `Render` take a `period`:

- `0`: shared mode at the Windows engine period, usually 10 ms. Other applications can use the device.
- Anything else, such as `8*time.Millisecond`: exclusive mode at that period with 24-bit samples. Other applications cannot use the device.

The lowest period that works depends on the driver and its buffer setting, and can be higher than the minimum the driver reports. If the `periods` count logged on exit is well below run time divided by period, or `gaps` or `dropouts` keep rising, use a longer period.

`AudioStream` is a live buffer for one reader. Reading removes the audio, and old audio is dropped so latency cannot build up.

Try both with your instrument, after setting the device names in `examples/main.go`:

```sh
go run ./examples
go run ./examples -exclusive 8ms
go run ./examples -asio 64
```

For playing live, use `PassthroughASIO`. It needs the ASIO driver of your audio interface and plays the mix of all inputs on every output, inside the driver's callback. Do not use it with an interface that has loopback inputs enabled, they would feed back. On a Focusrite USB interface the driver reports a 7.8 ms round trip at 64 frames and 5.5 ms at 32. The driver may keep the buffer size you choose for other applications too.

```go
err := record.PassthroughASIO("Focusrite USB ASIO", 64, nil, ctx)
```

A buffer size of `0` keeps the size set in the driver's control panel. `ASIODrivers()` and `CaptureDevices()` return the names that work right now.

Pass an `AudioStream` instead of `nil` to listen in on the mix, for example with a tuner.

## Platforms

- Windows

## Prerequisite

### Windows

No additional prerequisites are required.

## Usage

### Capturing Audio

The following is an example of capturing audio from a specified device:

```go
package main

import (
    "context"
    "log"

    "github.com/soockee/go-record"
)

func main() {
    stream := record.NewAudioStream()
    ctx := context.Background()
    err := record.Capture(stream, "Microphone (Realtek High Definition Audio)", 0, ctx)
    if err != nil {
        log.Fatal(err)
    }
}
```

### Rendering Audio

The following is an example of rendering audio to a specified device:

```go
package main

import (
    "context"
    "log"

    "github.com/soockee/go-record"
)

func main() {
    stream := record.NewAudioStream()
    ctx := context.Background()
    go record.Capture(stream, "Microphone (Realtek High Definition Audio)", 0, ctx)
    err := record.Render(stream, "Speakers (Realtek High Definition Audio)", 0, ctx)
    if err != nil {
        log.Fatal(err)
    }
}
```

### Listing Devices

The following is an example of listing all active render devices:

```go
package main

import (
    "fmt"

    "github.com/moutend/go-wca/pkg/wca"
    "github.com/soockee/go-record"
)

func main() {
    mmde := wca.NewIMMDeviceEnumerator()
    devices := record.ListDevices(mmde, record.ERender, record.DEVICE_STATE_ACTIVE)
    for _, device := range devices {
        fmt.Println(device.Name.String())
    }
}
```

### Finding a Device by Name

The following is an example of finding a device by its name:

```go
package main

import (
    "fmt"
    "log"

    "github.com/moutend/go-wca/pkg/wca"
    "github.com/soockee/go-record"
)

func main() {
    mmde := wca.NewIMMDeviceEnumerator()
    device, err := record.FindDeviceByName(mmde, "Speakers (Realtek High Definition Audio)", record.ERender, record.DEVICE_STATE_ACTIVE)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(device.Name.String())
}
```

## Functions

### Capture

The `Capture` function captures audio from a specified device and exposes it as a stream.

```go
func Capture(stream *AudioStream, deviceName string, period time.Duration, ctx context.Context) error
```

- `stream`: The `AudioStream` object to which the captured audio will be written.
- `deviceName`: The name of the audio device to capture from.
- `period`: See [Latency](#latency).
- `ctx`: The context to control the capture process.

### Render

The `Render` function renders audio to a specified device from a provided audio stream.

```go
func Render(stream *AudioStream, deviceName string, period time.Duration, ctx context.Context) error
```

- `stream`: The `AudioStream` object from which the audio will be read.
- `deviceName`: The name of the audio device to render to. It must use the same format as the stream.
- `period`: See [Latency](#latency).
- `ctx`: The context to control the rendering process.

### ListDevices

The `ListDevices` function lists all audio devices of a specified type and state.

```go
func ListDevices(mmde *wca.IMMDeviceEnumerator, deviceType DeviceType, deviceState DeviceState) []*Device
```

- `mmde`: The device enumerator object.
- `deviceType`: The type of devices to list (e.g., `ERender`, `ECapture`).
- `deviceState`: The state of devices to list (e.g., `DEVICE_STATE_ACTIVE`).

### FindDeviceByName

The `FindDeviceByName` function finds an audio device by its name.

```go
func FindDeviceByName(mmde *wca.IMMDeviceEnumerator, deviceName string, deviceType DeviceType, deviceState DeviceState) (*Device, error)
```

- `mmde`: The device enumerator object.
- `deviceName`: The name of the device to find.
- `deviceType`: The type of device to find (e.g., `ERender`, `ECapture`).
- `deviceState`: The state of the device to find (e.g., `DEVICE_STATE_ACTIVE`).
