package deviceunlock

import "context"

const (
	Disabled  = "disabled"
	Unlocked  = "unlocked"
	Suspended = "suspended"
	Preparing = "preparing"
	Failed    = "failed"
	Verifying = "verifying"
	Entering  = "unlocking"
)

type Result struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type Policy struct {
	Enabled                        bool
	Strategy, Version, Boot, Block string
}

// The durable claim precedes the first key. After dispatch only verified success or
// explicit administrator recovery can release it, even across restarts.
type Store interface {
	UnlockPolicy(context.Context, string) (Policy, error)
	BindBoot(context.Context, string, string, string) error
	ClaimPIN(context.Context, string, string, string) (string, error)
	ReleaseUnused(context.Context, string, string, string) error
	CompleteUnlock(context.Context, string, string, string) error
}

type Target struct {
	ID, Serial, Boot string
	// Valid must check the live capture, viewers and physical identity.
	Valid   func(context.Context) bool
	Notify  func(Result)
	SendKey func(context.Context, int) error
}

type UnlockExecutor struct {
	Detector ScreenDetector
	Store    Store
}

func New(adb Shell, store Store) *UnlockExecutor {
	return &UnlockExecutor{Detector: ScreenDetector{adb: adb}, Store: store}
}
