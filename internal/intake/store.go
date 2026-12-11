package intake

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type storeDoc struct {
	Version              int                 `json:"version"`
	Links                map[string]Link     `json:"links"`
	Tasks                map[string]TaskItem `json:"tasks"`
	AttachmentLink       map[string]string   `json:"attachmentLink,omitempty"`
	AttachmentUploadedAt map[string]int64    `json:"attachmentUploadedAt,omitempty"`
}

type diskStore struct {
	path        string
	writeMu     sync.Mutex
	persistedSq atomic.Uint64
	writeHook   func() error // test hook to simulate atomic write failures
}

func (ds *diskStore) persistedSeq() uint64 {
	if ds == nil {
		return 0
	}
	return ds.persistedSq.Load()
}

func newDiskStore(storePath string) *diskStore {
	return &diskStore{path: strings.TrimSpace(storePath)}
}

func writeAtomic0600(targetPath string, raw []byte) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("storage path is empty")
	}
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-intake-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (ds *diskStore) load() (storeDoc, error) {
	empty := storeDoc{
		Version:              1,
		Links:                make(map[string]Link),
		Tasks:                make(map[string]TaskItem),
		AttachmentLink:       make(map[string]string),
		AttachmentUploadedAt: make(map[string]int64),
	}
	if ds == nil || ds.path == "" {
		return empty, nil
	}
	raw, err := os.ReadFile(ds.path)
	if err != nil {
		if os.IsNotExist(err) {
			return empty, nil
		}
		return empty, err
	}
	var doc storeDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%d", ds.path, time.Now().UnixNano())
		if bErr := writeAtomic0600(backup, raw); bErr != nil {
			return empty, fmt.Errorf("corrupt intake store (%w); backup failed: %v", err, bErr)
		}
		return empty, fmt.Errorf("corrupt intake store backed up to %s: %w", filepath.Base(backup), err)
	}
	if doc.Links == nil {
		doc.Links = make(map[string]Link)
	}
	if doc.Tasks == nil {
		doc.Tasks = make(map[string]TaskItem)
	}
	if doc.AttachmentLink == nil {
		doc.AttachmentLink = make(map[string]string)
	}
	if doc.AttachmentUploadedAt == nil {
		doc.AttachmentUploadedAt = make(map[string]int64)
	}
	return doc, nil
}

func (ds *diskStore) saveSnapshot(seq uint64, doc storeDoc) error {
	if ds == nil {
		return nil
	}
	if ds.writeHook != nil {
		if err := ds.writeHook(); err != nil {
			return err
		}
	}
	if ds.path == "" {
		ds.writeMu.Lock()
		if seq > ds.persistedSq.Load() {
			ds.persistedSq.Store(seq)
		}
		ds.writeMu.Unlock()
		return nil
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	ds.writeMu.Lock()
	defer ds.writeMu.Unlock()
	if seq <= ds.persistedSq.Load() {
		return nil
	}
	if err := writeAtomic0600(ds.path, append(raw, '\n')); err != nil {
		return err
	}
	ds.persistedSq.Store(seq)
	return nil
}

func cloneAttachments(in []AttachmentRef) []AttachmentRef {
	if len(in) == 0 {
		return nil
	}
	out := make([]AttachmentRef, len(in))
	copy(out, in)
	return out
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneLink(l Link) Link {
	l.ReadOnlyPaths = cloneStringSlice(l.ReadOnlyPaths)
	l.WritablePaths = cloneStringSlice(l.WritablePaths)
	return l
}

func cloneTask(t TaskItem) TaskItem {
	t.ReadOnlyPaths = cloneStringSlice(t.ReadOnlyPaths)
	t.WritablePaths = cloneStringSlice(t.WritablePaths)
	t.Attachments = cloneAttachments(t.Attachments)
	if len(t.Comments) > 0 {
		comments := make([]TaskComment, len(t.Comments))
		for i, c := range t.Comments {
			c.Attachments = cloneAttachments(c.Attachments)
			comments[i] = c
		}
		t.Comments = comments
	}
	return t
}

func portalAttachments(in []AttachmentRef, token string) []AttachmentRef {
	if len(in) == 0 {
		return nil
	}
	out := make([]AttachmentRef, len(in))
	for i, a := range in {
		a.URL = "/api/hoxi/intake/portal/attachments/" + a.ID
		if token != "" {
			a.URL += "?token=" + token
		}
		out[i] = a
	}
	return out
}

func desktopAttachments(in []AttachmentRef) []AttachmentRef {
	if len(in) == 0 {
		return nil
	}
	out := make([]AttachmentRef, len(in))
	for i, a := range in {
		a.URL = "/api/hoxi/attachments/" + a.ID + "/content"
		out[i] = a
	}
	return out
}

func toPortalTask(t TaskItem, token string) PortalTask {
	var comments []TaskComment
	if len(t.Comments) > 0 {
		comments = make([]TaskComment, len(t.Comments))
		for i, c := range t.Comments {
			c.Attachments = portalAttachments(c.Attachments, token)
			comments[i] = c
		}
	}
	return PortalTask{
		ID:             t.ID,
		SubmitterLabel: t.SubmitterLabel,
		ProjectName:    t.ProjectName,
		Title:          t.Title,
		Description:    t.Description,
		Steps:          t.Steps,
		Attachments:    portalAttachments(t.Attachments, token),
		Comments:       comments,
		Status:         t.Status,
		HasTimeline:    strings.TrimSpace(t.SessionID) != "",
		DeveloperNote:  t.DeveloperNote,
		Summary:        SanitizeAssistantText(t.Summary),
		Error:          ScrubLocalPaths(t.Error),
		CreatedAt:      t.CreatedAt,
		UpdatedAt:      t.UpdatedAt,
		Revision:       t.Revision,
		ApprovedAt:     t.ApprovedAt,
		CompletedAt:    t.CompletedAt,
	}
}

func toDesktopTask(t TaskItem) TaskItem {
	out := cloneTask(t)
	out.Attachments = desktopAttachments(out.Attachments)
	for i := range out.Comments {
		out.Comments[i].Attachments = desktopAttachments(out.Comments[i].Attachments)
	}
	return out
}

func (s *Service) pruneCompletedTasksLocked(directory string) ([]TaskItem, map[string]string, map[string]int64, []string) {
	var dirTasks []TaskItem
	for _, t := range s.tasks {
		if t.Directory == directory {
			dirTasks = append(dirTasks, t)
		}
	}
	if len(dirTasks) <= MaxTasksPerProject {
		return nil, nil, nil, nil
	}
	sort.Slice(dirTasks, func(i, j int) bool { return dirTasks[i].UpdatedAt < dirTasks[j].UpdatedAt })
	excess := len(dirTasks) - MaxTasksPerProject
	prunedCandidates := make(map[string]bool)
	prunedSessionless := make(map[string]bool)
	var prunedTasks []TaskItem
	for _, t := range dirTasks {
		if excess <= 0 {
			break
		}
		if t.Status == StatusResolved || t.Status == StatusRejected {
			hasSession := strings.TrimSpace(t.SessionID) != ""
			for _, a := range t.Attachments {
				prunedCandidates[a.ID] = true
				if !hasSession {
					prunedSessionless[a.ID] = true
				}
			}
			for _, c := range t.Comments {
				for _, a := range c.Attachments {
					prunedCandidates[a.ID] = true
					if !hasSession {
						prunedSessionless[a.ID] = true
					}
				}
			}
			prunedTasks = append(prunedTasks, cloneTask(t))
			s.indexTaskSessionLocked(t.ID, t.SessionID, "")
			s.cleanupTaskRuntimeLocked(t.ID)
			delete(s.tasks, t.ID)
			excess--
		}
	}
	if len(prunedCandidates) == 0 {
		return prunedTasks, nil, nil, nil
	}
	referenced, sessionBacked := s.referencedAttachmentIDsLocked()
	var blobsToDelete []string
	prunedAttLinks := make(map[string]string)
	prunedAttTimes := make(map[string]int64)
	for attID := range prunedCandidates {
		if !referenced[attID] {
			if lID, ok := s.attachmentLink[attID]; ok {
				prunedAttLinks[attID] = lID
			}
			if ts, ok := s.attachmentUploadedAt[attID]; ok {
				prunedAttTimes[attID] = ts
			}
			delete(s.attachmentLink, attID)
			delete(s.attachmentUploadedAt, attID)
			if prunedSessionless[attID] && !sessionBacked[attID] {
				blobsToDelete = append(blobsToDelete, attID)
			}
		}
	}
	return prunedTasks, prunedAttLinks, prunedAttTimes, blobsToDelete
}
