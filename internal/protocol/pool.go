package protocol

import "time"

const PoolMaxSize = 16

type PoolEntry struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	MemoryMB  float64   `json:"memory_mb,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type PoolKind struct {
	Size      int         `json:"size"`
	Ready     int         `json:"ready"`
	Snapshot  bool        `json:"snapshot"`
	Sandboxes []PoolEntry `json:"sandboxes"`
}

type PoolStatus struct {
	Browser PoolKind `json:"browser"`
}

type SetPoolRequest struct {
	Browser *int `json:"browser"`
}
