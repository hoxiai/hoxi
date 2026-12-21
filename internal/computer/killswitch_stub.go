//go:build !(darwin && cgo) && !windows

package computer

func (nativeBackend) ArmKillSwitch(onTrigger func()) (func(), bool) {
	return nil, false
}
