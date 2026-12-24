package computer

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

//go:embed virtual_desktop_driver.py
var virtualDesktopDriverPy string

const (
	DefaultVirtualDesktopImage  = "hoxi-virtual-desktop:local"
	DefaultVirtualDesktopBase   = "debian:13"
	DefaultVirtualDesktopWidth  = 1280
	DefaultVirtualDesktopHeight = 800
)

const virtualDesktopEntrypointSh = `#!/bin/sh
set -eu
W="${HOXI_VD_WIDTH:-1280}"
H="${HOXI_VD_HEIGHT:-800}"
rm -f /tmp/hoxi-vdesktop-ready /tmp/hoxi-dbus-addr
Xvfb :99 -screen 0 "${W}x${H}x24" -ac +extension RANDR >/tmp/xvfb.log 2>&1 &
i=0
while [ ! -S /tmp/.X11-unix/X99 ] && [ "$i" -lt 100 ]; do
  sleep 0.1
  i=$((i + 1))
done
export DISPLAY=:99
export GTK_MODULES=gail:atk-bridge
export NO_AT_BRIDGE=0
export QT_LINUX_ACCESSIBILITY_ALWAYS_ON=1
exec dbus-run-session -- sh -c '
  printf "%s" "$DBUS_SESSION_BUS_ADDRESS" > /tmp/hoxi-dbus-addr
  chmod 600 /tmp/hoxi-dbus-addr
  if [ -x /usr/libexec/at-spi-bus-launcher ]; then
    /usr/libexec/at-spi-bus-launcher --launch-immediately >/tmp/atspi.log 2>&1 &
  fi
  openbox >/tmp/openbox.log 2>&1 &
  sleep 0.4
  touch /tmp/hoxi-vdesktop-ready
  while true; do sleep 3600; done
'
`

const virtualDesktopDockerfile = `ARG BASE_IMAGE=debian:13
FROM ${BASE_IMAGE}
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
    xvfb openbox dbus-x11 at-spi2-core gir1.2-atspi-2.0 python3-gi gir1.2-gtk-3.0 \
    xdotool imagemagick tesseract-ocr x11-utils ca-certificates \
    fonts-dejavu-core fonts-wqy-microhei \
  && rm -rf /var/lib/apt/lists/*
RUN mkdir -p /opt/hoxi /workspace
COPY vdesktop_driver.py /opt/hoxi/vdesktop_driver.py
COPY entrypoint.sh /opt/hoxi/entrypoint.sh
RUN chmod 755 /opt/hoxi/vdesktop_driver.py /opt/hoxi/entrypoint.sh
ENV DISPLAY=:99
ENTRYPOINT ["/opt/hoxi/entrypoint.sh"]
`

// VirtualDesktopOptions configures an isolated per-session container desktop.
type VirtualDesktopOptions struct {
	Image             string `json:"image,omitempty"`
	Width             int    `json:"width,omitempty"`
	Height            int    `json:"height,omitempty"`
	MountWorkspace    bool   `json:"mountWorkspace,omitempty"`
	WorkspaceReadOnly bool   `json:"workspaceReadOnly,omitempty"`
	AllowNetwork      bool   `json:"allowNetwork,omitempty"`
	AutoApprove       bool   `json:"autoApprove,omitempty"`
}

// VirtualDesktopInfo summarizes local container runtime availability and the
// active session's isolated virtual desktop state.
type VirtualDesktopInfo struct {
	Available         bool   `json:"available"`
	Runtime           string `json:"runtime,omitempty"`
	Image             string `json:"image"`
	ImageReady        bool   `json:"imageReady"`
	Active            bool   `json:"active"`
	ContainerID       string `json:"containerID,omitempty"`
	Width             int    `json:"width,omitempty"`
	Height            int    `json:"height,omitempty"`
	WorkspaceMounted  bool   `json:"workspaceMounted,omitempty"`
	WorkspaceReadOnly bool   `json:"workspaceReadOnly,omitempty"`
	NetworkDisabled   bool   `json:"networkDisabled,omitempty"`
}

var validContainerImageRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,190}$`)

func detectContainerRuntime(ctx context.Context) (string, string) {
	if override := strings.TrimSpace(os.Getenv("HOXI_CONTAINER_RUNTIME")); override != "" {
		if path, err := exec.LookPath(override); err == nil {
			return filepath.Base(path), path
		}
	}
	var foundName, foundPath string
	for _, candidate := range []string{"podman", "docker"} {
		path, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		if foundPath == "" {
			foundName, foundPath = candidate, path
		}
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		ok := subproc.CommandContext(probeCtx, path, "info").Run() == nil
		cancel()
		if ok {
			return candidate, path
		}
	}
	return foundName, foundPath
}

func containerImageExists(ctx context.Context, runtimePath, image string) bool {
	if runtimePath == "" || image == "" {
		return false
	}
	return subproc.CommandContext(ctx, runtimePath, "image", "exists", image).Run() == nil ||
		subproc.CommandContext(ctx, runtimePath, "image", "inspect", image).Run() == nil
}

func normalizeVirtualDesktopOptions(opts VirtualDesktopOptions) (VirtualDesktopOptions, error) {
	opts.Image = strings.TrimSpace(opts.Image)
	if opts.Image == "" {
		opts.Image = DefaultVirtualDesktopImage
	}
	if !validContainerImageRe.MatchString(opts.Image) || strings.HasPrefix(opts.Image, "-") {
		return VirtualDesktopOptions{}, errors.New("invalid_virtual_desktop_image")
	}
	if opts.Width == 0 {
		opts.Width = DefaultVirtualDesktopWidth
	}
	if opts.Height == 0 {
		opts.Height = DefaultVirtualDesktopHeight
	}
	if opts.Width < 800 || opts.Width > 1920 || opts.Height < 600 || opts.Height > 1200 {
		return VirtualDesktopOptions{}, errors.New("invalid_virtual_desktop_resolution")
	}
	return opts, nil
}

// buildVirtualDesktopRunArgs constructs hardened container run arguments with
// zero host port bindings, dropped Linux capabilities, PID/memory caps, and
// network disabled by default.
func buildVirtualDesktopRunArgs(containerName string, scope Scope, opts VirtualDesktopOptions) []string {
	args := []string{
		"run", "-d", "--rm",
		"--name", containerName,
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit=256",
		"--memory=2g",
		"--shm-size=512m",
		"-e", "HOXI_VD_WIDTH=" + strconv.Itoa(opts.Width),
		"-e", "HOXI_VD_HEIGHT=" + strconv.Itoa(opts.Height),
	}
	if !opts.AllowNetwork {
		args = append(args, "--network=none")
	}
	if opts.MountWorkspace && scope.Directory != "" {
		mountSpec := "type=bind,source=" + scope.Directory + ",target=/workspace"
		if opts.WorkspaceReadOnly {
			mountSpec += ",readonly=true"
		}
		args = append(args, "--mount", mountSpec)
	}
	args = append(args, opts.Image)
	return args
}

// VirtualDesktopStatus probes the local container runtime, image readiness, and
// whether the given scope currently runs an isolated virtual desktop.
func (s *Service) VirtualDesktopStatus(ctx context.Context, scope Scope, image string) VirtualDesktopInfo {
	img := strings.TrimSpace(image)
	if img == "" {
		img = DefaultVirtualDesktopImage
	}
	name, path := detectContainerRuntime(ctx)
	info := VirtualDesktopInfo{
		Available: path != "",
		Runtime:   name,
		Image:     img,
	}
	if path != "" {
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		info.ImageReady = containerImageExists(probeCtx, path, img)
		cancel()
	}
	s.mu.Lock()
	if g := s.grants[scope]; g != nil && g.VirtualDesktop {
		if vd, ok := g.backend.(*virtualDesktopBackend); ok {
			info.Active = true
			info.ContainerID = vd.containerID
			info.Width = vd.width
			info.Height = vd.height
			info.WorkspaceMounted = vd.workspaceMounted
			info.WorkspaceReadOnly = vd.workspaceReadOnly
			info.NetworkDisabled = vd.networkDisabled
			info.Image = vd.image
		}
	}
	s.mu.Unlock()
	return info
}

// BuildVirtualDesktopImage builds the local Debian-based isolated virtual
// desktop OCI image (Xvfb + Openbox + AT-SPI2 + xdotool + ImageMagick + Tesseract).
func (s *Service) BuildVirtualDesktopImage(ctx context.Context, image, baseImage string) (string, error) {
	_, runtimePath := detectContainerRuntime(ctx)
	if runtimePath == "" {
		return "", errors.New("container_runtime_not_found")
	}
	img := strings.TrimSpace(image)
	if img == "" {
		img = DefaultVirtualDesktopImage
	}
	if !validContainerImageRe.MatchString(img) || strings.HasPrefix(img, "-") {
		return "", errors.New("invalid_virtual_desktop_image")
	}
	base := strings.TrimSpace(baseImage)
	if base == "" {
		base = DefaultVirtualDesktopBase
	}
	if !validContainerImageRe.MatchString(base) || strings.HasPrefix(base, "-") {
		return "", errors.New("invalid_virtual_desktop_image")
	}
	tmpDir, err := os.MkdirTemp("", "hoxi-vdesktop-build-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	if err := os.WriteFile(filepath.Join(tmpDir, "Dockerfile"), []byte(virtualDesktopDockerfile), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "vdesktop_driver.py"), []byte(virtualDesktopDriverPy), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "entrypoint.sh"), []byte(virtualDesktopEntrypointSh), 0o700); err != nil {
		return "", err
	}
	cmd := subproc.CommandContext(ctx, runtimePath, "build", "--build-arg", "BASE_IMAGE="+base, "-t", img, tmpDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		return "", fmt.Errorf("virtual_desktop_image_build_failed: %w: %s", err, msg)
	}
	return img, nil
}

// StartVirtualDesktop launches a disposable isolated Linux X11 desktop container
// bound to scope and attaches it as an isolated session grant.
func (s *Service) StartVirtualDesktop(ctx context.Context, scope Scope, rawOpts VirtualDesktopOptions) (*Grant, VirtualDesktopInfo, error) {
	opts, err := normalizeVirtualDesktopOptions(rawOpts)
	if err != nil {
		return nil, VirtualDesktopInfo{}, err
	}
	if opts.MountWorkspace && strings.Contains(scope.Directory, ",") {
		return nil, VirtualDesktopInfo{}, errors.New("invalid_workspace_mount_path")
	}
	runtimeName, runtimePath := detectContainerRuntime(ctx)
	if runtimePath == "" {
		return nil, VirtualDesktopInfo{}, errors.New("container_runtime_not_found")
	}
	if !containerImageExists(ctx, runtimePath, opts.Image) {
		return nil, VirtualDesktopInfo{}, errors.New("virtual_desktop_image_not_built")
	}

	s.mu.Lock()
	startGen := s.generation
	s.mu.Unlock()

	containerName := "hoxi-vd-" + opaqueID()[:12]
	runArgs := buildVirtualDesktopRunArgs(containerName, scope, opts)
	runCmd := subproc.CommandContext(ctx, runtimePath, runArgs...)
	var runStdout, runStderr bytes.Buffer
	runCmd.Stdout = &runStdout
	runCmd.Stderr = &runStderr
	if err := runCmd.Run(); err != nil {
		if ctx.Err() != nil {
			rmCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = subproc.CommandContext(rmCtx, runtimePath, "rm", "-f", containerName).Run()
			cancel()
		}
		errMsg := strings.TrimSpace(runStderr.String())
		if errMsg == "" {
			errMsg = strings.TrimSpace(runStdout.String())
		}
		return nil, VirtualDesktopInfo{}, fmt.Errorf("virtual_desktop_start_failed: %w: %s", err, errMsg)
	}
	cid := strings.TrimSpace(runStdout.String())
	if nl := strings.LastIndexByte(cid, '\n'); nl >= 0 {
		cid = strings.TrimSpace(cid[nl+1:])
	}
	if cid == "" || strings.ContainsAny(cid, " \t\r") {
		cid = containerName
	}
	destroyContainer := func() {
		rmCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = subproc.CommandContext(rmCtx, runtimePath, "rm", "-f", containerName).Run()
	}

	// Wait for Xvfb + D-Bus + AT-SPI2 readiness inside the container.
	ready := false
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			destroyContainer()
			return nil, VirtualDesktopInfo{}, ctx.Err()
		}
		if subproc.CommandContext(ctx, runtimePath, "exec", cid, "test", "-f", "/tmp/hoxi-vdesktop-ready").Run() == nil {
			ready = true
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !ready {
		destroyContainer()
		return nil, VirtualDesktopInfo{}, errors.New("virtual_desktop_not_ready")
	}

	vd := &virtualDesktopBackend{
		runtimeName:       runtimeName,
		runtimePath:       runtimePath,
		containerID:       cid,
		image:             opts.Image,
		width:             opts.Width,
		height:            opts.Height,
		workspaceMounted:  opts.MountWorkspace && scope.Directory != "",
		workspaceReadOnly: opts.WorkspaceReadOnly,
		networkDisabled:   !opts.AllowNetwork,
	}
	app := App{
		ID:       "vdesktop:" + containerName,
		PID:      1,
		Name:     fmt.Sprintf("Virtual Desktop (%dx%d)", opts.Width, opts.Height),
		BundleID: "dev.hoxi.virtual-desktop",
		Path:     runtimeName + "://" + containerName,
		Started:  strconv.FormatInt(s.now().Unix(), 10),
	}

	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		destroyContainer()
		return nil, VirtualDesktopInfo{}, err
	}
	if s.generation != startGen {
		s.mu.Unlock()
		destroyContainer()
		return nil, VirtualDesktopInfo{}, errors.New("computer_grant_superseded")
	}
	if s.grants[scope] == nil && len(s.grants) >= 32 {
		s.mu.Unlock()
		destroyContainer()
		return nil, VirtualDesktopInfo{}, errors.New("computer_grant_limit_reached")
	}
	var prevCleanup func()
	if previous := s.grants[scope]; previous != nil {
		prevCleanup = previous.cleanup
		previous.cleanup = nil
		signalGrantStateLocked(previous, false)
		if previous.cancel != nil {
			previous.cancel()
		}
	}
	s.generation++
	grant := &sessionGrant{
		Grant: Grant{
			ControlID:      opaqueID(),
			App:            app,
			Scope:          scope,
			Active:         true,
			VirtualDesktop: true,
			AutoApprove:    opts.AutoApprove,
			ExecutionMode:  ExecutionModeBackground,
			YieldToUser:    false,
		},
		generation:   s.generation,
		observations: make(map[string]observation),
		stateCh:      make(chan struct{}),
		backend:      vd,
		cleanup:      destroyContainer,
	}
	s.grants[scope] = grant
	copied := grant.Grant
	s.mu.Unlock()

	if prevCleanup != nil {
		prevCleanup()
	}
	s.syncKillSwitch()
	copied.KillSwitchArmed = s.KillSwitchArmed()
	s.notifyStateChanged()
	return &copied, s.VirtualDesktopStatus(ctx, scope, opts.Image), nil
}

// LaunchVirtualDesktopApp starts a GUI executable inside the session's active
// isolated virtual desktop container (e.g. ["python3", "/workspace/app.py"]).
func (s *Service) LaunchVirtualDesktopApp(ctx context.Context, scope Scope, argv []string) (int, error) {
	if len(argv) == 0 || len(argv) > 32 {
		return 0, errors.New("invalid_command")
	}
	for _, arg := range argv {
		if strings.TrimSpace(arg) == "" || len(arg) > 1024 {
			return 0, errors.New("invalid_command")
		}
	}
	s.mu.Lock()
	g := s.grants[scope]
	var vd *virtualDesktopBackend
	if g != nil && !g.Paused && g.VirtualDesktop {
		vd, _ = g.backend.(*virtualDesktopBackend)
	}
	s.mu.Unlock()
	if vd == nil {
		return 0, errors.New("virtual_desktop_not_active")
	}
	return vd.LaunchApp(ctx, argv)
}
