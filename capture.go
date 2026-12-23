package record

import (
	"context"
	"fmt"
	"log/slog"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
)

// GetFormat returns the shared mode mix format of a device.
func GetFormat(deviceName string) (wca.WAVEFORMATEX, error) {
	uninit, err := initCOM(ole.COINIT_MULTITHREADED)
	if err != nil {
		return wca.WAVEFORMATEX{}, err
	}
	defer uninit()

	ac, err := activate(deviceName, EAll)
	if err != nil {
		return wca.WAVEFORMATEX{}, err
	}
	defer ac.Release()

	var wfx *wca.WAVEFORMATEX
	if err := ac.GetMixFormat(&wfx); err != nil {
		return wca.WAVEFORMATEX{}, fmt.Errorf("failed to get mix format: %w", err)
	}
	defer ole.CoTaskMemFree(uintptr(unsafe.Pointer(wfx)))
	return *wfx, nil
}

// Capture writes audio from the device to the stream until ctx is cancelled,
// then closes the stream. A period of 0 uses shared mode. Any other period uses
// exclusive mode: lower latency, but other applications cannot use the device.
func Capture(stream *AudioStream, deviceName string, period time.Duration, ctx context.Context) error {
	defer stream.Close()

	uninit, err := initCOM(ole.COINIT_MULTITHREADED)
	if err != nil {
		return err
	}
	defer uninit()

	c, err := openClient(deviceName, ECapture, period)
	if err != nil {
		return err
	}
	defer c.close()

	var acc *wca.IAudioCaptureClient
	if err := c.ac.GetService(wca.IID_IAudioCaptureClient, &acc); err != nil {
		return fmt.Errorf("failed to get audio capture client: %w", err)
	}
	defer acc.Release()

	stream.Start(c.format)
	defer raisePriority()()

	if err := c.ac.Start(); err != nil {
		return fmt.Errorf("failed to start audio client: %w", err)
	}
	defer c.ac.Stop()

	return captureLoop(ctx, stream, c, acc)
}

// captureLoop must not allocate: a garbage collection pause here is audible.
func captureLoop(ctx context.Context, stream *AudioStream, c *client, acc *wca.IAudioCaptureClient) error {
	var (
		data                        *byte
		packetFrames, frames, flags uint32
		packets, gaps               int
		blockAlign                  = int(c.format.NBlockAlign)
		silence                     = make([]byte, int(c.bufferFrames)*blockAlign)
	)
	defer func() { slog.Info("Capture stopped", slog.Int("packets", packets), slog.Int("gaps", gaps)) }()

	for ctx.Err() == nil {
		if err := c.wait(); err != nil {
			return err
		}
		for {
			if err := acc.GetNextPacketSize(&packetFrames); err != nil {
				return fmt.Errorf("failed to get packet size: %w", err)
			}
			if packetFrames == 0 {
				break
			}
			if err := acc.GetBuffer(&data, &frames, &flags, nil, nil); err != nil {
				return fmt.Errorf("failed to get buffer: %w", err)
			}
			n := int(frames) * blockAlign
			if flags&wca.AUDCLNT_BUFFERFLAGS_SILENT != 0 {
				stream.Write(silence[:n])
			} else {
				stream.Write(unsafe.Slice(data, n))
			}
			// Windows always flags the first packet as a discontinuity.
			if packets > 0 && flags&wca.AUDCLNT_BUFFERFLAGS_DATA_DISCONTINUITY != 0 {
				gaps++
			}
			packets++
			if err := acc.ReleaseBuffer(frames); err != nil {
				return fmt.Errorf("failed to release buffer: %w", err)
			}
		}
	}
	return nil
}
