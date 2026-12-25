package converter

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// QueuedJob represents one PDF waiting in Combine Mode to be merged.
type QueuedJob struct {
	ID        string `json:"id"`
	JobName   string `json:"job_name"`
	PDFPath   string `json:"pdf_path"`
	SizeBytes int64  `json:"size_bytes"`
	AddedAt   string `json:"added_at"`
}

// CombineQueue stores intermediate PDFs in FIFO order when Combine Mode is enabled.
type CombineQueue struct {
	mu    sync.Mutex
	dir   string
	items []QueuedJob
}

// NewCombineQueue creates a CombineQueue backed by staging directory dir.
func NewCombineQueue(dir string) (*CombineQueue, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &CombineQueue{dir: dir}, nil
}

// Add moves or copies srcPDF into the staging queue and records metadata.
func (q *CombineQueue) Add(jobName, srcPDF string) (QueuedJob, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	id := fmt.Sprintf("%d", time.Now().UnixNano())
	dst := filepath.Join(q.dir, id+".pdf")

	data, err := os.ReadFile(srcPDF)
	if err != nil {
		return QueuedJob{}, err
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return QueuedJob{}, err
	}

	item := QueuedJob{
		ID:        id,
		JobName:   jobName,
		PDFPath:   dst,
		SizeBytes: int64(len(data)),
		AddedAt:   time.Now().Format("15:04:05"),
	}
	q.items = append(q.items, item)
	return item, nil
}

// List returns a snapshot of queued items.
func (q *CombineQueue) List() []QueuedJob {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]QueuedJob, len(q.items))
	copy(out, q.items)
	return out
}

// Remove deletes a single item by ID.
func (q *CombineQueue) Remove(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, it := range q.items {
		if it.ID == id {
			_ = os.Remove(it.PDFPath)
			q.items = append(q.items[:i], q.items[i+1:]...)
			return true
		}
	}
	return false
}

// Clear removes all queued items and their staging files.
func (q *CombineQueue) Clear() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.items {
		_ = os.Remove(it.PDFPath)
	}
	q.items = nil
}

// TakeAll atomically drains and returns all queued items.
func (q *CombineQueue) TakeAll() []QueuedJob {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]QueuedJob, len(q.items))
	copy(out, q.items)
	q.items = nil
	return out
}
