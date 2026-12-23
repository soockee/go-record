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

// Render plays the stream on the device until ctx is cancelled or the stream is
// closed. The device must use the stream's format. See Capture for period.
//
// shortcut: no resampling, so two devices with separate clocks drift and drop or
// repeat a period now and then; resample when that must be inaudible.
func Render(stream *AudioStream, deviceName string, period time.Duration, ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case <-stream.Done():
		return nil
	case <-stream.Ready():
	}

	uninit, err := initCOM(ole.COINIT_MULTITHREADED)
	if err != nil {
		return err
	}
	defer uninit()

	c, err := openClient(deviceName, ERender, period)
	if err != nil {
		return err
	}
	defer c.close()

	if in := stream.Format(); in != c.format {
		return fmt.Errorf("stream format %+v does not match device format %+v", in, c.format)
	}

	var arc *wca.IAudioRenderClient
	if err := c.ac.GetService(wca.IID_IAudioRenderClient, &arc); err != nil {
		return fmt.Errorf("failed to get audio render client: %w", err)
	}
	defer arc.Release()

	defer raisePriority()()

	// The device needs one period to play before its first event.
	if err := writePeriod(stream, c, arc, new(int)); err != nil {
		return err
	}
	if err := c.ac.Start(); err != nil {
		return fmt.Errorf("failed to start audio client: %w", err)
	}
	defer c.ac.Stop()

	return renderLoop(ctx, stream, c, arc, period != 0)
}

// renderLoop must not allocate: a garbage collection pause here is audible.
func renderLoop(ctx context.Context, stream *AudioStream, c *client, arc *wca.IAudioRenderClient, exclusive bool) error {
	var (
		padding           uint32
		periods, dropouts int
	)
	defer func() { slog.Info("Render stopped", slog.Int("periods", periods), slog.Int("dropouts", dropouts)) }()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-stream.Done():
			return nil
		default:
		}
		if err := c.wait(); err != nil {
			return err
		}
		// Exclusive mode hands over a whole buffer per event. In shared mode,
		// queue one period instead of filling the buffer, which would add latency.
		if !exclusive {
			if err := c.ac.GetCurrentPadding(&padding); err != nil {
				return fmt.Errorf("failed to get current padding: %w", err)
			}
			if padding >= c.periodFrames {
				continue
			}
		}
		if err := writePeriod(stream, c, arc, &dropouts); err != nil {
			return err
		}
		periods++
	}
}

// writePeriod queues one period from the stream, or silence if too few are buffered.
func writePeriod(stream *AudioStream, c *client, arc *wca.IAudioRenderClient, dropouts *int) error {
	var data *byte
	frames := c.periodFrames
	if err := arc.GetBuffer(frames, &data); err != nil {
		return fmt.Errorf("failed to get render buffer: %w", err)
	}
	var flags uint32
	if !stream.Read(unsafe.Slice(data, int(frames)*int(c.format.NBlockAlign))) {
		flags = wca.AUDCLNT_BUFFERFLAGS_SILENT
		*dropouts++
	}
	if err := arc.ReleaseBuffer(frames, flags); err != nil {
		return fmt.Errorf("failed to release render buffer: %w", err)
	}
	return nil
}
