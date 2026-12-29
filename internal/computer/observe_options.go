package computer

import (
	"context"
	"errors"
	"time"
)

// ObserveOptions tunes screenshot capture, Set-of-Mark annotation, local OCR
// fallback, and optional high-resolution region cropping (zoom).
type ObserveOptions struct {
	Image           bool
	Annotate        bool
	OCR             *bool
	Region          *Rect
	CoordinateSpace string
	RefObservation  string
}

// RegionCaptureBackend optionally captures a native-resolution crop of a
// window-relative sub-region directly from the OS compositor.
type RegionCaptureBackend interface {
	CaptureRegion(ctx context.Context, app App, window Window, region Rect, freshAfter time.Time) (imageB64 string, width, height int, err error)
}

func (s *Service) ObserveWithOptions(ctx context.Context, scope Scope, window string, opts ObserveOptions) (Snapshot, error) {
	return s.observeWithOptions(ctx, scope, window, opts, nil, nil)
}

func (s *Service) observeWithOptions(ctx context.Context, scope Scope, window string, opts ObserveOptions, expected *grantEpoch, record func(Snapshot) bool) (Snapshot, error) {
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	}
	return s.observeLockedWithOptions(ctx, scope, window, opts, expected, record, time.Time{})
}

func (s *Service) observeLockedWithOptions(
	ctx context.Context,
	scope Scope,
	window string,
	opts ObserveOptions,
	expected *grantEpoch,
	record func(Snapshot) bool,
	freshAfter time.Time,
) (Snapshot, error) {
	s.mu.Lock()
	grant := s.grants[scope]
	if expected != nil && !expected.matches(grant) {
		s.mu.Unlock()
		return Snapshot{}, errors.New("app_permission_changed")
	}
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return Snapshot{}, errors.New("app_permission_required_or_paused")
	}
	target, epoch := grant.App, grantEpoch{grant, grant.generation}
	be := s.backendForGrant(grant)
	var refObs *observation
	if opts.RefObservation != "" {
		if existing, ok := grant.observations[opts.RefObservation]; ok && s.now().Sub(existing.at) <= 5*time.Minute {
			copied := existing
			refObs = &copied
		}
	}
	s.mu.Unlock()

	if opts.Image {
		defer func() {
			s.mu.Lock()
			current := epoch.matches(s.grants[scope])
			s.mu.Unlock()
			if !current {
				s.releaseCaptureCache("")
			}
		}()
	}
	if err := s.aliveWithBackend(ctx, be, target); err != nil {
		return Snapshot{}, err
	}

	// If region capture is requested and backend supports native region capture,
	// inspect AX first without capturing the full window, then capture the crop.
	_, hasNativeRegion := be.(RegionCaptureBackend)
	captureFull := opts.Image && !(opts.Region != nil && hasNativeRegion)
	snapshot, err := s.inspectWithBackend(ctx, be, target, window, captureFull, freshAfter)
	if err != nil {
		return Snapshot{}, err
	}
	if len(snapshot.Windows) > 64 {
		snapshot.Windows = snapshot.Windows[:64]
	}
	if len(snapshot.Elements) > 300 {
		snapshot.Elements = snapshot.Elements[:300]
		snapshot.ElementsComplete = false
	}
	selectedWindow, ok := snapshotWindow(snapshot, window)
	if !ok {
		return Snapshot{}, errNoVisibleTargetWindow
	}
	for i := range snapshot.Elements {
		elem := &snapshot.Elements[i]
		elem.WindowID = selectedWindow.ID
		if elem.Secure {
			elem.Value = ""
			elem.Name = ""
		}
		if elem.Bounds.Width > 0 && elem.Bounds.Height > 0 {
			bounds := relativeBounds(elem.Bounds, selectedWindow.Bounds)
			elem.WindowBounds = &bounds
		}
	}

	var resolvedRegion *Rect
	if opts.Region != nil {
		reg, rErr := resolveRegionToWindow(*opts.Region, opts.CoordinateSpace, selectedWindow, refObs)
		if rErr != nil {
			return Snapshot{}, rErr
		}
		resolvedRegion = &reg
		if opts.Image {
			regionCaptured := false
			if rb, ok := be.(RegionCaptureBackend); ok {
				imgB64, rw, rh, cErr := rb.CaptureRegion(ctx, target, selectedWindow, reg, freshAfter)
				if cErr == nil && imgB64 != "" {
					snapshot.Image = imgB64
					snapshot.Width = rw
					snapshot.Height = rh
					regionCaptured = true
				} else {
					// Fall back to full capture + Go crop if native region capture fails.
					fullSnap, fErr := s.inspectWithBackend(ctx, be, target, selectedWindow.ID, true, freshAfter)
					if fErr != nil {
						return Snapshot{}, fErr
					}
					snapshot.Image = fullSnap.Image
					snapshot.Width = fullSnap.Width
					snapshot.Height = fullSnap.Height
					if cropped, cw, ch, cok := cropSnapshotImage(snapshot.Image, selectedWindow.Bounds, reg); cok {
						snapshot.Image = cropped
						snapshot.Width = cw
						snapshot.Height = ch
						regionCaptured = true
					}
				}
			} else if cropped, cw, ch, cok := cropSnapshotImage(snapshot.Image, selectedWindow.Bounds, reg); cok {
				snapshot.Image = cropped
				snapshot.Width = cw
				snapshot.Height = ch
				regionCaptured = true
			}
			if !regionCaptured {
				return Snapshot{}, errors.New("region_capture_unavailable")
			}
		}
		snapshot.Region = resolvedRegion
	}

	if len(snapshot.Image) > 20<<20 {
		return Snapshot{}, errors.New("capture_exceeds_budget")
	}

	// Capture digest of the raw unannotated image before OCR/SoM overlays.
	rawImgDigest := imageDigest(snapshot.Image)
	snapshot.rawImageDigest = rawImgDigest

	if resolvedRegion != nil {
		filtered := filterElementsToRegion(snapshot.Elements, *resolvedRegion)
		for i := range filtered {
			filtered[i].ID = i + 1
		}
		snapshot.Elements = filtered
	}

	// Optional local OS OCR fusion when AX elements are sparse or explicitly requested.
	if opts.Image && snapshot.Image != "" {
		wantOCR := false
		if opts.OCR != nil {
			wantOCR = *opts.OCR
		} else {
			wantOCR = shouldAutoRunOCR(snapshot.Elements)
		}
		if wantOCR {
			if ocrBackend, ok := be.(OCRBackend); ok {
				ocrWindow := selectedWindow
				if resolvedRegion != nil {
					ocrWindow.Bounds = Rect{
						X:      selectedWindow.Bounds.X + resolvedRegion.X,
						Y:      selectedWindow.Bounds.Y + resolvedRegion.Y,
						Width:  resolvedRegion.Width,
						Height: resolvedRegion.Height,
					}
				}
				if boxes, ocrErr := ocrBackend.RecognizeWindowText(ctx, target, ocrWindow, snapshot.Image); ocrErr == nil && len(boxes) > 0 {
					if resolvedRegion != nil {
						for i := range boxes {
							boxes[i].Bounds.X += resolvedRegion.X
							boxes[i].Bounds.Y += resolvedRegion.Y
						}
					}
					beforeLen := len(snapshot.Elements)
					snapshot.Elements = mergeOCRElements(snapshot.Elements, selectedWindow, boxes, 300)
					if len(snapshot.Elements) > beforeLen {
						snapshot.OCRApplied = true
					}
				}
			}
		}
	}

	if resolvedRegion != nil {
		for i := range snapshot.Elements {
			snapshot.Elements[i].ID = i + 1
		}
	}

	if opts.Image && opts.Annotate && snapshot.Image != "" && len(snapshot.Elements) > 0 {
		annotated, count := annotateSnapshotImage(snapshot.Image, selectedWindow.Bounds, resolvedRegion, snapshot.Elements)
		if count > 0 {
			snapshot.Image = annotated
			snapshot.Annotated = true
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !epoch.matches(s.grants[scope]) {
		return Snapshot{}, errors.New("app_permission_changed")
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	snapshot.App = target
	if record != nil && !record(snapshot) {
		return snapshot, nil
	}
	token := opaqueID()
	for id, old := range grant.observations {
		if s.now().Sub(old.at) > 5*time.Minute {
			delete(grant.observations, id)
		}
	}
	if len(grant.observations) >= 32 {
		var oldest string
		var stamp time.Time
		for id, old := range grant.observations {
			if oldest == "" || old.at.Before(stamp) {
				oldest = id
				stamp = old.at
			}
		}
		delete(grant.observations, oldest)
	}
	imgW, imgH := 0, 0
	if snapshot.Image != "" {
		imgW, imgH = snapshot.Width, snapshot.Height
	}
	grant.observations[token] = observation{
		at:          s.now(),
		window:      selectedWindow,
		elements:    append([]Element(nil), snapshot.Elements...),
		imageDigest: rawImgDigest,
		imageWidth:  imgW,
		imageHeight: imgH,
		cropRegion:  resolvedRegion,
	}
	for i := range snapshot.Elements {
		snapshot.Elements[i].NativeID = ""
	}
	snapshot.ObservationID = token
	return snapshot, nil
}

func (s *Service) clearObservationsForEpoch(scope Scope, epoch grantEpoch) {
	s.mu.Lock()
	if grant := s.grants[scope]; epoch.matches(grant) {
		clear(grant.observations)
	}
	s.mu.Unlock()
}

func (s *Service) dropObservationForEpoch(scope Scope, epoch grantEpoch, id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	if grant := s.grants[scope]; epoch.matches(grant) {
		delete(grant.observations, id)
	}
	s.mu.Unlock()
}

// observePostAction reads the acted window after input and falls back to the
// app's current top visible window if the acted transient popup/sheet closed
// as a direct result of the click/key.
func (s *Service) observePostAction(
	ctx context.Context,
	scope Scope,
	windowID string,
	opts ObserveOptions,
	epoch *grantEpoch,
	freshAfter time.Time,
) (Snapshot, error) {
	snap, err := s.observeLockedWithOptions(ctx, scope, windowID, opts, epoch, nil, freshAfter)
	if err != nil && windowID != "" && errors.Is(err, errNoVisibleTargetWindow) {
		return s.observeLockedWithOptions(ctx, scope, "", opts, epoch, nil, freshAfter)
	}
	return snap, err
}
