package record

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
)

const (
	hrBufferSizeNotAligned = 0x88890019 // AUDCLNT_E_BUFFER_SIZE_NOT_ALIGNED
	eventTimeoutMs         = 2000
)

var (
	procCoCreateInstance                = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	avrt                                = windows.NewLazySystemDLL("avrt.dll")
	procAvSetMmThreadCharacteristics    = avrt.NewProc("AvSetMmThreadCharacteristicsW")
	procAvRevertMmThreadCharacteristics = avrt.NewProc("AvRevertMmThreadCharacteristics")
)

// waveFormatExtensible mirrors WAVEFORMATEXTENSIBLE. The fields are repeated
// because Go would pad an embedded WAVEFORMATEX from 18 to 20 bytes.
type waveFormatExtensible struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	size           uint16
	validBits      uint16
	channelMask    uint32
	subFormat      [16]byte
}

var subFormatPCM = [16]byte{1, 0, 0, 0, 0, 0, 0x10, 0, 0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}

// client is an initialized, event-driven WASAPI client.
type client struct {
	ac           *wca.IAudioClient
	event        windows.Handle
	format       wca.WAVEFORMATEX
	bufferFrames uint32
	periodFrames uint32
}

// initCOM ties the goroutine to its thread and initializes COM on it.
func initCOM(threading uint32) (func(), error) {
	runtime.LockOSThread()
	if err := ole.CoInitializeEx(0, threading); err != nil {
		var oleErr *ole.OleError
		// S_FALSE: already initialized on this thread, still needs CoUninitialize.
		if !errors.As(err, &oleErr) || oleErr.Code() != 1 {
			runtime.UnlockOSThread()
			return nil, fmt.Errorf("failed to initialize COM: %w", err)
		}
	}
	return func() {
		ole.CoUninitialize()
		runtime.UnlockOSThread()
	}, nil
}

// raisePriority asks Windows to schedule the current thread for pro audio.
func raisePriority() func() {
	var taskIndex uint32
	name, _ := windows.UTF16PtrFromString("Pro Audio")
	h, _, err := procAvSetMmThreadCharacteristics.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&taskIndex)))
	if h == 0 {
		slog.Warn("Running without real-time priority, audio may drop out", slog.Any("error", err))
		return func() {}
	}
	return func() { procAvRevertMmThreadCharacteristics.Call(h) }
}

// activate returns an uninitialized client for the device. COM must be initialized.
func activate(deviceName string, flow DeviceType) (*wca.IAudioClient, error) {
	var mmde *wca.IMMDeviceEnumerator
	if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
		return nil, fmt.Errorf("failed to create device enumerator: %w", err)
	}
	defer mmde.Release()

	device, err := FindDeviceByName(mmde, deviceName, flow, DEVICE_STATE_ACTIVE)
	if err != nil {
		return nil, fmt.Errorf("failed to find device by name: %w", err)
	}
	defer device.Device.Release()

	var ac *wca.IAudioClient
	if err := device.Device.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
		return nil, fmt.Errorf("failed to activate audio client: %w", err)
	}
	return ac, nil
}

// openClient initializes the device: shared mode at the Windows mix format and
// engine period if period is 0, else exclusive mode at the given period.
func openClient(deviceName string, flow DeviceType, period time.Duration) (*client, error) {
	ac, err := activate(deviceName, flow)
	if err != nil {
		return nil, err
	}
	c := &client{ac: ac}

	var mix *wca.WAVEFORMATEX
	if err := ac.GetMixFormat(&mix); err != nil {
		c.close()
		return nil, fmt.Errorf("failed to get mix format: %w", err)
	}
	defer ole.CoTaskMemFree(uintptr(unsafe.Pointer(mix)))

	exclusive := period != 0
	if exclusive {
		wfx := exclusiveFormat(mix)
		c.format = *(*wca.WAVEFORMATEX)(unsafe.Pointer(&wfx))
		err = c.initExclusive(deviceName, flow, wca.REFERENCE_TIME(period/100), (*wca.WAVEFORMATEX)(unsafe.Pointer(&wfx)))
	} else {
		var defaultPeriod wca.REFERENCE_TIME
		if err := ac.GetDevicePeriod(&defaultPeriod, nil); err != nil {
			c.close()
			return nil, fmt.Errorf("failed to get device period: %w", err)
		}
		c.format = *mix
		c.periodFrames = uint32((int64(defaultPeriod)*int64(mix.NSamplesPerSec) + 5_000_000) / 10_000_000)
		err = ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK, 0, 0, mix, nil)
	}
	if err != nil {
		c.close()
		return nil, fmt.Errorf("failed to initialize audio client: %w", err)
	}

	if err := c.ac.GetBufferSize(&c.bufferFrames); err != nil {
		c.close()
		return nil, fmt.Errorf("failed to get buffer size: %w", err)
	}
	if exclusive {
		c.periodFrames = c.bufferFrames
	}

	if c.event, err = windows.CreateEvent(nil, 0, 0, nil); err != nil {
		c.close()
		return nil, fmt.Errorf("failed to create event: %w", err)
	}
	if err := c.ac.SetEventHandle(uintptr(c.event)); err != nil {
		c.close()
		return nil, fmt.Errorf("failed to set event handle: %w", err)
	}
	slog.Info("Audio device opened", slog.String("device", deviceName), slog.Bool("exclusive", exclusive),
		slog.Any("format", c.format), slog.Any("periodFrames", c.periodFrames))
	return c, nil
}

// exclusiveFormat keeps the rate and channels of the mix format as packed 24-bit PCM.
// shortcut: 24-bit only, probe more formats when a device rejects it (0x88890008).
func exclusiveFormat(mix *wca.WAVEFORMATEX) waveFormatExtensible {
	align := mix.NChannels * 3
	wfx := waveFormatExtensible{
		formatTag:      0xfffe, // WAVE_FORMAT_EXTENSIBLE
		channels:       mix.NChannels,
		samplesPerSec:  mix.NSamplesPerSec,
		avgBytesPerSec: mix.NSamplesPerSec * uint32(align),
		blockAlign:     align,
		bitsPerSample:  24,
		size:           22,
		validBits:      24,
		subFormat:      subFormatPCM,
	}
	if mix.CbSize >= 22 {
		wfx.channelMask = (*waveFormatExtensible)(unsafe.Pointer(mix)).channelMask
	}
	return wfx
}

func (c *client) initExclusive(deviceName string, flow DeviceType, period wca.REFERENCE_TIME, wfx *wca.WAVEFORMATEX) error {
	initialize := func() error {
		return c.ac.Initialize(wca.AUDCLNT_SHAREMODE_EXCLUSIVE, wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK, period, period, wfx, nil)
	}
	err := initialize()
	var oleErr *ole.OleError
	if !errors.As(err, &oleErr) || uint32(oleErr.Code()) != hrBufferSizeNotAligned {
		return err
	}

	// The device wants another size: ask which, then retry on a fresh client.
	var frames uint32
	if err := c.ac.GetBufferSize(&frames); err != nil {
		return err
	}
	rate := int64(wfx.NSamplesPerSec)
	period = wca.REFERENCE_TIME((int64(frames)*10_000_000 + rate/2) / rate)
	c.ac.Release()
	if c.ac, err = activate(deviceName, flow); err != nil {
		return err
	}
	return initialize()
}

// wait blocks until the device needs attention.
func (c *client) wait() error {
	r, err := windows.WaitForSingleObject(c.event, eventTimeoutMs)
	if err != nil {
		return fmt.Errorf("failed to wait for audio device: %w", err)
	}
	if r != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("audio device stopped responding")
	}
	return nil
}

func (c *client) close() {
	if c.ac != nil {
		c.ac.Release()
	}
	if c.event != 0 {
		windows.CloseHandle(c.event)
	}
}
