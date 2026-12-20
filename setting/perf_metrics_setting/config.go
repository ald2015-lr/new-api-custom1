package perf_metrics_setting

import (
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

type PerfMetricsSetting struct {
	Enabled       bool   `json:"enabled"`
	FlushInterval int    `json:"flush_interval"`
	BucketTime    string `json:"bucket_time"`
	RetentionDays int    `json:"retention_days"`
	// StatusWindowHours is how many recent hours the model square's status
	// bars and their success rate cover.
	StatusWindowHours int `json:"status_window_hours"`
}

const (
	DefaultStatusWindowHours = 6
	MinStatusWindowHours     = 1
	MaxStatusWindowHours     = 7 * 24
)

// The defaults give the model square five-minute status bars over the last
// six hours that other nodes sharing the database see within a minute.
// Sites that saved other values keep them.
var perfMetricsSetting = PerfMetricsSetting{
	Enabled:           true,
	FlushInterval:     1,
	BucketTime:        "5min",
	RetentionDays:     0,
	StatusWindowHours: DefaultStatusWindowHours,
}

func init() {
	config.GlobalConfig.Register("perf_metrics_setting", &perfMetricsSetting)
}

func GetSetting() PerfMetricsSetting {
	return perfMetricsSetting
}

func GetBucketSeconds() int64 {
	switch perfMetricsSetting.BucketTime {
	case "minute":
		return 60
	case "5min":
		return 300
	case "hour":
		return 3600
	default:
		return 3600
	}
}

func GetFlushIntervalMinutes() int {
	if perfMetricsSetting.FlushInterval < 1 {
		return 1
	}
	return perfMetricsSetting.FlushInterval
}

// GetStatusWindowHours is the status window in hours; a stored value outside
// 1–168 (edited by hand) reads as the default.
func GetStatusWindowHours() int {
	hours := perfMetricsSetting.StatusWindowHours
	if hours < MinStatusWindowHours || hours > MaxStatusWindowHours {
		return DefaultStatusWindowHours
	}
	return hours
}

// ParseStatusWindowHours reads a status window saved from the settings page:
// an integer from 1 to 168.
func ParseStatusWindowHours(value string) (int, error) {
	hours, err := strconv.Atoi(value)
	if err != nil || hours < MinStatusWindowHours || hours > MaxStatusWindowHours {
		return 0, common.NewMessage("Status bar time range must be an integer between 1 and 168 hours")
	}
	return hours, nil
}
