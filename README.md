<div align="center">

# go-record

[![Test](https://img.shields.io/github/actions/workflow/status/soockee/go-record/test.yml?branch=main&style=flat-square&label=Test)](https://github.com/soockee/go-record/actions/workflows/test.yml)
[![Go Reference](https://img.shields.io/badge/Go-Reference-00ADD8?style=flat-square&logo=go&logoColor=white)](https://pkg.go.dev/github.com/soockee/go-record)
![Windows](https://img.shields.io/badge/Platform-Windows-0078D4?style=flat-square)

Capture and play live audio on Windows from Go, using WASAPI or ASIO.

[Get started](#get-started) • [Choose a path](#choose-a-path) • [Usage](#usage) • [Limitations](#limitations)

</div>

## Features

- **Live audio**: a small buffer that drops old audio instead of building up delay
- **Low latency**: plays an instrument back inside the ASIO driver's callback
- **Works with any recording device**: WASAPI is part of Windows and needs no extra driver
- **No cgo**: builds with the Go toolchain alone

## Get started

You need Windows and Go 1.27 or later.

```sh
go get github.com/soockee/go-record
```

To hear your instrument through Go, set the device names in [`examples/main.go`](examples/main.go) and run one of these:

```sh
go run ./examples                  # WASAPI, shared
go run ./examples -exclusive 8ms   # WASAPI, exclusive
go run ./examples -asio 64         # ASIO
```

> [!WARNING]
> These play the input on the output. Turn the volume down first, and do not use a microphone next to speakers.

## Choose a path

| Path | Works with | Delay | Other apps |
| --- | --- | --- | --- |
| WASAPI shared | almost every device | highest | keep working |
| WASAPI exclusive | devices that accept 24-bit audio | medium | cannot use the device |
| ASIO | interfaces with an ASIO driver | lowest | depends on the driver |

Use shared mode for recording and analysis, and ASIO for playing live. A Focusrite USB interface reports a round trip of 7.8 ms at 64 frames and 5.5 ms at 32.

## Usage

### Find devices

```go
devices, err := record.CaptureDevices() // names for Capture
drivers, err := record.ASIODrivers()    // names for PassthroughASIO
```

`ASIODrivers` tries every installed driver and returns only those that work now.

### Capture audio

`Capture` writes to an `AudioStream` until the context is cancelled. `Read` fills a buffer, or returns `false` if there is not enough audio yet.

```go
stream := record.NewAudioStream()
go func() {
	if err := record.Capture(stream, "Microphone (Yeti Stereo Microphone)", 0, ctx); err != nil {
		log.Print(err)
	}
}()

select {
case <-stream.Ready():
case <-stream.Done(): // Capture failed
	return
}

format := stream.Format()
buf := make([]byte, format.NAvgBytesPerSec/10) // 100 ms
for ctx.Err() == nil {
	if !stream.Read(buf) {
		time.Sleep(5 * time.Millisecond)
		continue
	}
	// use buf
}
```

The third argument is the period. `0` uses shared mode, and any other value, such as `8*time.Millisecond`, uses exclusive mode.

### Play a stream

`Render` plays a stream on an output device and takes the same period argument. The device must use the stream's format.

```go
err := record.Render(stream, "Speakers (Focusrite USB Audio)", 0, ctx)
```

### Play an instrument live

```go
err := record.PassthroughASIO("Focusrite USB ASIO", 64, nil, ctx)
```

This plays the mix of all inputs on every output. The second argument is the buffer size in frames, and `0` keeps the size set in the driver's control panel. Pass an `AudioStream` instead of `nil` to listen in, as [go-tuner](https://github.com/soockee/go-tuner) does.

> [!TIP]
> The shortest exclusive period or ASIO buffer that works depends on the driver. If the `gaps`, `dropouts` or `overloads` logged at the end keep rising, use a larger value. The same applies if `periods` is well below the run time divided by the period.

## Limitations

- An `AudioStream` has one reader, and reading removes the audio.
- There is no resampling. Two devices with separate clocks drift apart and skip now and then.
- ASIO supports 32-bit integer samples, and one driver at a time per process.
- ASIO mixes every input, so loopback inputs feed back.
- An ASIO driver may keep the buffer size you choose for other applications.
