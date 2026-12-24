package videoquality

import (
	"errors"
	"fmt"
	"strings"
)

type Profile struct {
	ID      string
	Label   string
	MaxSize int
	BitRate string // Decimal bits per second for scrcpy-server, empty for its default.
	MaxFPS  int
}

var profiles = []Profile{
	{ID: "480p", Label: "流畅 · 480p", MaxSize: 854, BitRate: "1000000", MaxFPS: 30},
	{ID: "720p", Label: "均衡 · 720p", MaxSize: 1280, BitRate: "2000000", MaxFPS: 30},
	{ID: "1080p", Label: "高清 · 1080p", MaxSize: 1920, BitRate: "4000000", MaxFPS: 30},
	{ID: "original", Label: "原始分辨率", MaxSize: 0, BitRate: "", MaxFPS: 0},
}

func All() []Profile { return append([]Profile(nil), profiles...) }

func Normalize(id string) (Profile, error) {
	id = strings.TrimSpace(strings.ToLower(id))
	for _, p := range profiles {
		if p.ID == id {
			return p, nil
		}
	}
	return Profile{}, fmt.Errorf("unsupported video quality %q", id)
}

func Default() Profile { p, _ := Normalize("720p"); return p }

func Rank(id string) int {
	for i, p := range profiles {
		if p.ID == id {
			return i
		}
	}
	return -1
}

func Min(a, b string) (string, error) {
	if _, err := Normalize(a); err != nil {
		return "", err
	}
	if _, err := Normalize(b); err != nil {
		return "", err
	}
	if Rank(a) < Rank(b) {
		return a, nil
	}
	return b, nil
}

func Validate(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("画质不能为空")
	}
	_, err := Normalize(id)
	return err
}
