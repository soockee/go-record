package record

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Method positions in the IASIO vtable.
const (
	asioRelease        = 2
	asioInit           = 3
	asioGetError       = 6
	asioStart          = 7
	asioStop           = 8
	asioGetChannels    = 9
	asioGetLatencies   = 10
	asioGetBufferSize  = 11
	asioGetSampleRate  = 13
	asioGetChannelInfo = 18
	asioCreateBuffers  = 19
	asioDisposeBuffers = 20
	asioOutputReady    = 23
)

const (
	asioInt32LSB = 18 // ASIOSTInt32LSB

	// Selectors of the asioMessage callback.
	asioSelectorSupported = 1
	asioEngineVersion     = 2
	asioResetRequest      = 3
	asioOverload          = 15
)

type asioDriver struct {
	vtable *[24]uintptr
}

// The directive keeps pointers passed as uintptr alive and in place.
//
//go:uintptrescapes
func (d *asioDriver) call(method int, args ...uintptr) int32 {
	r, _, _ := syscall.SyscallN(d.vtable[method], append([]uintptr{uintptr(unsafe.Pointer(d))}, args...)...)
	return int32(r)
}

type asioBufferInfo struct {
	isInput int32
	channel int32
	buffers [2]unsafe.Pointer
}

type asioChannelInfo struct {
	channel, isInput, isActive, group, sampleType int32
	name                                          [32]byte
}

// asioSession is what the driver's callbacks work on. ASIO passes them no user
// data, so there is one per process.
type asioSession struct {
	driver      *asioDriver
	in, out     [][2][]int32
	outputReady bool
	tap         *AudioStream // nil if nobody listens
	reset       chan struct{}

	last      time.Time
	maxGap    time.Duration
	callbacks int
	overloads atomic.Int64
}

var (
	asioMu      sync.Mutex // held while a driver runs
	asioCurrent asioSession

	// Referenced by the driver while it runs, so it must not be on a stack.
	asioCallbacks = [4]uintptr{
		windows.NewCallback(asioBufferSwitch),
		windows.NewCallback(func(uintptr) uintptr { return 0 }), // sampleRateDidChange
		windows.NewCallback(asioMessage),
		windows.NewCallback(func(params, index, direct uintptr) uintptr { return asioBufferSwitch(index, direct) }),
	}
)

// asioBufferSwitch runs on the driver's thread and must not block or allocate.
func asioBufferSwitch(index, _ uintptr) uintptr {
	s := &asioCurrent
	i := index & 1
	mixToAll(s.out, s.in, int(i))
	if s.tap != nil {
		mix := s.out[0][i]
		s.tap.Write(unsafe.Slice((*byte)(unsafe.Pointer(&mix[0])), len(mix)*4))
	}
	if s.outputReady {
		s.driver.call(asioOutputReady)
	}
	now := time.Now()
	if s.callbacks > 0 {
		s.maxGap = max(s.maxGap, now.Sub(s.last))
	}
	s.last = now
	s.callbacks++
	return 0
}

// mixToAll writes the sum of all inputs to every output, so an instrument on one
// input is heard on both sides. Sums beyond full scale are clipped.
func mixToAll(out, in [][2][]int32, buffer int) {
	for n := range out[0][buffer] {
		var sum int64
		for ch := range in {
			sum += int64(in[ch][buffer][n])
		}
		sample := int32(min(max(sum, math.MinInt32), math.MaxInt32))
		for ch := range out {
			out[ch][buffer][n] = sample
		}
	}
}

func asioMessage(selector, value, _, _ uintptr) uintptr {
	switch uint32(selector) {
	case asioSelectorSupported:
		switch uint32(value) {
		case asioEngineVersion, asioResetRequest, asioOverload:
			return 1
		}
	case asioEngineVersion:
		return 2
	case asioResetRequest:
		select {
		case asioCurrent.reset <- struct{}{}:
		default:
		}
		return 1
	case asioOverload:
		asioCurrent.overloads.Add(1)
		return 1
	}
	return 0
}

// PassthroughASIO plays the mix of an ASIO driver's inputs on all its outputs
// until ctx is cancelled. It mixes inside the driver's callback, so it adds no
// latency of its own. bufferFrames is the size the driver should use, or 0 for
// the size set in its control panel; smaller is faster but drops out sooner.
// Only one can run per process.
//
// If tap is not nil, it receives the mix as mono 32-bit PCM, for example for a
// tuner, and is closed at the end.
//
// shortcut: 32-bit integer samples only, convert when a driver uses another type.
// shortcut: mixes every input, select one when an interface has loopback inputs,
// which would feed back.
func PassthroughASIO(driverName string, bufferFrames int, tap *AudioStream, ctx context.Context) error {
	if tap != nil {
		defer tap.Close()
	}
	if !asioMu.TryLock() {
		return errors.New("an ASIO driver is already running")
	}
	defer asioMu.Unlock()

	// ASIO drivers are apartment-threaded and have no proxy for other threads.
	uninit, err := initCOM(ole.COINIT_APARTMENTTHREADED)
	if err != nil {
		return err
	}
	defer uninit()

	d, err := openASIO(driverName)
	if err != nil {
		return err
	}
	defer d.call(asioRelease)

	var minSize, maxSize, preferred, granularity int32
	if rc := d.call(asioGetBufferSize, uintptr(unsafe.Pointer(&minSize)), uintptr(unsafe.Pointer(&maxSize)),
		uintptr(unsafe.Pointer(&preferred)), uintptr(unsafe.Pointer(&granularity))); rc != 0 {
		return fmt.Errorf("failed to get ASIO buffer size: %s (%d)", d.lastError(), rc)
	}
	if bufferFrames == 0 {
		bufferFrames = int(preferred)
	}
	if bufferFrames < int(minSize) || bufferFrames > int(maxSize) {
		return fmt.Errorf("ASIO buffer size %d is outside the driver's range %d to %d", bufferFrames, minSize, maxSize)
	}

	infos, err := d.channelPairs()
	if err != nil {
		return err
	}

	if rc := d.call(asioCreateBuffers, uintptr(unsafe.Pointer(&infos[0])), uintptr(len(infos)),
		uintptr(bufferFrames), uintptr(unsafe.Pointer(&asioCallbacks))); rc != 0 {
		return fmt.Errorf("failed to create ASIO buffers: %s (%d)", d.lastError(), rc)
	}
	defer d.call(asioDisposeBuffers)

	asioCurrent = asioSession{driver: d, tap: tap, reset: make(chan struct{}, 1)}
	s := &asioCurrent
	for _, info := range infos {
		var b [2][]int32
		for i, p := range info.buffers {
			b[i] = unsafe.Slice((*int32)(p), bufferFrames)
			clear(b[i])
		}
		if info.isInput == 1 {
			s.in = append(s.in, b)
		} else {
			s.out = append(s.out, b)
		}
	}
	s.outputReady = d.call(asioOutputReady) == 0

	var rate float64
	var latencyIn, latencyOut int32
	d.call(asioGetSampleRate, uintptr(unsafe.Pointer(&rate)))
	d.call(asioGetLatencies, uintptr(unsafe.Pointer(&latencyIn)), uintptr(unsafe.Pointer(&latencyOut)))
	slog.Info("ASIO driver opened", slog.String("driver", driverName), slog.Int("bufferFrames", bufferFrames),
		slog.Float64("rate", rate), slog.Any("latencyIn", latencyIn), slog.Any("latencyOut", latencyOut),
		slog.String("roundTrip", fmt.Sprintf("%.1fms", float64(latencyIn+latencyOut)/rate*1000)))

	if tap != nil {
		tap.Start(wca.WAVEFORMATEX{
			WFormatTag:      1, // WAVE_FORMAT_PCM
			NChannels:       1,
			NSamplesPerSec:  uint32(rate),
			NAvgBytesPerSec: uint32(rate) * 4,
			NBlockAlign:     4,
			WBitsPerSample:  32,
		})
	}
	if rc := d.call(asioStart); rc != 0 {
		return fmt.Errorf("failed to start ASIO driver: %s (%d)", d.lastError(), rc)
	}
	defer func() {
		d.call(asioStop)
		slog.Info("ASIO stopped", slog.Int("callbacks", s.callbacks), slog.Duration("longestGap", s.maxGap),
			slog.Int64("overloads", s.overloads.Load()))
	}()

	select {
	case <-ctx.Done():
		return nil
	case <-s.reset:
		return errors.New("ASIO driver settings changed, start again")
	}
}

// ASIODrivers returns the names of the ASIO drivers that PassthroughASIO can use
// now. It tries each installed driver, because many are installed without their
// device being connected. It fails while PassthroughASIO is running.
func ASIODrivers() ([]string, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\ASIO`, registry.ENUMERATE_SUB_KEYS)
	if errors.Is(err, registry.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to list ASIO drivers: %w", err)
	}
	defer key.Close()
	installed, err := key.ReadSubKeyNames(-1)
	if err != nil {
		return nil, fmt.Errorf("failed to list ASIO drivers: %w", err)
	}

	if !asioMu.TryLock() {
		return nil, errors.New("an ASIO driver is already running")
	}
	defer asioMu.Unlock()
	uninit, err := initCOM(ole.COINIT_APARTMENTTHREADED)
	if err != nil {
		return nil, err
	}
	defer uninit()

	var usable []string
	for _, name := range installed {
		d, err := openASIO(name)
		if err == nil {
			_, err = d.channelPairs()
			d.call(asioRelease)
		}
		if err != nil {
			slog.Debug("ASIO driver skipped", slog.String("driver", name), slog.Any("error", err))
			continue
		}
		usable = append(usable, name)
	}
	return usable, nil
}

// openASIO loads and initializes a driver, which fails if its device is not connected.
func openASIO(driverName string) (*asioDriver, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\ASIO\`+driverName, registry.QUERY_VALUE)
	if err != nil {
		return nil, fmt.Errorf("failed to find ASIO driver %q: %w", driverName, err)
	}
	defer key.Close()
	clsid, _, err := key.GetStringValue("CLSID")
	if err != nil {
		return nil, fmt.Errorf("failed to read ASIO driver CLSID: %w", err)
	}
	guid := ole.NewGUID(clsid)
	if guid == nil {
		return nil, fmt.Errorf("invalid ASIO driver CLSID %q", clsid)
	}

	// An ASIO driver uses its class ID as its interface ID too.
	var d *asioDriver
	const clsctxInprocServer = 1
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(guid)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(guid)), uintptr(unsafe.Pointer(&d))); hr != 0 {
		return nil, fmt.Errorf("failed to load ASIO driver: %w", ole.NewError(hr))
	}
	if d.call(asioInit, 0) != 1 {
		defer d.call(asioRelease)
		return nil, fmt.Errorf("failed to initialize ASIO driver: %s", d.lastError())
	}
	return d, nil
}

// channelPairs returns as many inputs as outputs, or an error if the driver has
// none or uses a sample format that PassthroughASIO does not support.
func (d *asioDriver) channelPairs() ([]asioBufferInfo, error) {
	var inputs, outputs int32
	if rc := d.call(asioGetChannels, uintptr(unsafe.Pointer(&inputs)), uintptr(unsafe.Pointer(&outputs))); rc != 0 {
		return nil, fmt.Errorf("failed to get ASIO channels: %s (%d)", d.lastError(), rc)
	}
	pairs := int(min(inputs, outputs))
	if pairs == 0 {
		return nil, errors.New("ASIO driver needs at least one input and one output")
	}

	infos := make([]asioBufferInfo, 0, 2*pairs)
	for ch := range int32(pairs) {
		for _, isInput := range []int32{1, 0} {
			info := asioChannelInfo{channel: ch, isInput: isInput}
			if rc := d.call(asioGetChannelInfo, uintptr(unsafe.Pointer(&info))); rc != 0 {
				return nil, fmt.Errorf("failed to get ASIO channel info: %s (%d)", d.lastError(), rc)
			}
			if info.sampleType != asioInt32LSB {
				return nil, fmt.Errorf("unsupported ASIO sample type %d", info.sampleType)
			}
			infos = append(infos, asioBufferInfo{isInput: isInput, channel: ch})
		}
	}
	return infos, nil
}

func (d *asioDriver) lastError() string {
	msg := make([]byte, 256)
	d.call(asioGetError, uintptr(unsafe.Pointer(&msg[0])))
	return windows.ByteSliceToString(msg)
}
