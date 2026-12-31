package arr

import (
	"encoding/json"
	"fmt"
)

type SystemStatus struct {
	AppName string `json:"appName"`
	Version string `json:"version"`
}

type Health struct {
	Source  string `json:"source"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

type DiskSpace struct {
	Path       string `json:"path"`
	Label      string `json:"label"`
	FreeSpace  int64  `json:"freeSpace"`
	TotalSpace int64  `json:"totalSpace"`
}

// Volume is a DiskSpace reading that keeps absent sizes distinguishable from zero.
type Volume struct {
	Path       string `json:"path"`
	FreeSpace  *int64 `json:"freeSpace"`
	TotalSpace *int64 `json:"totalSpace"`
}

type Tag struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type Page[T any] struct {
	Page         int `json:"page"`
	PageSize     int `json:"pageSize"`
	TotalRecords int `json:"totalRecords"`
	Records      []T `json:"records"`
}

func (p *Page[T]) UnmarshalJSON(data []byte) error {
	var value struct {
		Page         *int `json:"page"`
		PageSize     *int `json:"pageSize"`
		TotalRecords *int `json:"totalRecords"`
		Records      []T  `json:"records"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.Page == nil || value.PageSize == nil || value.TotalRecords == nil || value.Records == nil {
		return fmt.Errorf("missing pagination fields")
	}
	*p = Page[T]{Page: *value.Page, PageSize: *value.PageSize, TotalRecords: *value.TotalRecords, Records: value.Records}
	return nil
}

type StatusMessage struct {
	Title    string   `json:"title"`
	Messages []string `json:"messages"`
}

type QueueItem struct {
	ID                    int             `json:"id"`
	Title                 string          `json:"title"`
	SeriesID              int             `json:"seriesId"`
	EpisodeID             int             `json:"episodeId"`
	MovieID               int             `json:"movieId"`
	Status                string          `json:"status"`
	TrackedDownloadState  string          `json:"trackedDownloadState"`
	TrackedDownloadStatus string          `json:"trackedDownloadStatus"`
	StatusMessages        []StatusMessage `json:"statusMessages"`
	DownloadID            string          `json:"downloadId"`
	Size                  float64         `json:"size"`
	Sizeleft              float64         `json:"sizeleft"`
	Timeleft              string          `json:"timeleft"`
}
