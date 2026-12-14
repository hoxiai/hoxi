//go:build (!darwin && !windows) || (darwin && !cgo)

package overlay

import "runtime"

type stubDriver struct{}

func newPlatformDriver() platformDriver { return &stubDriver{} }

func (d *stubDriver) Capabilities() Capabilities {
	return Capabilities{
		Supported: false,
		Platform:  runtime.GOOS,
	}
}

func (d *stubDriver) PrimaryWorkArea() Rect {
	return Rect{X: 0, Y: 0, Width: 1440, Height: 900}
}

func (d *stubDriver) OpenOrUpdate(driverOpenParams) error { return ErrUnsupportedPlatform }
func (d *stubDriver) Update(driverOpenParams, bool) error { return ErrUnsupportedPlatform }
func (d *stubDriver) Close(string) error                  { return nil }
func (d *stubDriver) StartDrag(string) error              { return ErrUnsupportedPlatform }
func (d *stubDriver) DispatchJSON(string, string) error   { return ErrUnsupportedPlatform }
func (d *stubDriver) SetCallbacks(driverCallbacks)        {}
