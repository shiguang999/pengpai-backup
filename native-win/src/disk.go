package main

// DiskUsage is a JSON-friendly snapshot of the volume backing a directory.
type DiskUsage struct {
	Path        string  `json:"path"`
	TotalBytes  int64   `json:"totalBytes"`
	FreeBytes   int64   `json:"freeBytes"` // bytes available to the current user
	UsedBytes   int64   `json:"usedBytes"`
	UsedPercent float64 `json:"usedPercent"`
	Error       string  `json:"error,omitempty"`
}

func makeDiskUsage(path string, total, free uint64) DiskUsage {
	u := DiskUsage{Path: path}
	if total > 0 {
		u.TotalBytes = int64(total)
	}
	if free > total {
		free = total
	}
	u.FreeBytes = int64(free)
	u.UsedBytes = u.TotalBytes - u.FreeBytes
	if u.TotalBytes > 0 {
		u.UsedPercent = float64(u.UsedBytes) * 100 / float64(u.TotalBytes)
	}
	return u
}
