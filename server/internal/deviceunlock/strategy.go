package deviceunlock

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
)

const (
	StrategyAuto       = "auto"
	StrategyXiaomiMIUI = "xiaomi_miui"
)

type StrategyInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type Strategy interface {
	Info() StrategyInfo
	ActivateLockscreen(context.Context, *Executor, string, androidState) (androidState, error)
}

type StrategyProvider interface {
	DeviceUnlockStrategy(context.Context, string) (string, error)
}

type strategyRegistry struct {
	byID  map[string]Strategy
	order []string
}

func newStrategyRegistry() *strategyRegistry {
	r := &strategyRegistry{byID: make(map[string]Strategy)}
	r.Register(genericStrategy{})
	r.Register(miuiStrategy{})
	return r
}

func (r *strategyRegistry) Register(strategy Strategy) {
	info := strategy.Info()
	if info.ID == "" {
		panic("deviceunlock: strategy ID cannot be empty")
	}
	if _, exists := r.byID[info.ID]; !exists {
		r.order = append(r.order, info.ID)
	}
	r.byID[info.ID] = strategy
}

func (r *strategyRegistry) Get(id string) (Strategy, bool) {
	strategy, ok := r.byID[id]
	return strategy, ok
}

func (r *strategyRegistry) List() []StrategyInfo {
	result := make([]StrategyInfo, 0, len(r.order))
	for _, id := range r.order {
		result = append(result, r.byID[id].Info())
	}
	return result
}

var strategies = newStrategyRegistry()

func AvailableStrategies() []StrategyInfo {
	return strategies.List()
}

func IsKnownStrategy(id string) bool {
	_, ok := strategies.Get(id)
	return ok
}

type genericStrategy struct{}

func (genericStrategy) Info() StrategyInfo {
	return StrategyInfo{
		ID: StrategyAuto, Name: "默认策略（Android 通用）",
		Description: "使用标准 Android 唤醒与锁屏流程；不根据厂商或型号自动切换。",
	}
}

func (genericStrategy) ActivateLockscreen(ctx context.Context, e *Executor, serial string, state androidState) (androidState, error) {
	if state.wake == wakeAsleep || state.wake == wakeDozing {
		log.Printf("[deviceunlock] generic strategy: sending KEYCODE_WAKEUP")
		if err := e.keyevent(ctx, serial, "224"); err != nil {
			return androidState{}, fmt.Errorf("send Android KEYCODE_WAKEUP: %w", err)
		}
		nextState, err := e.waitFor(ctx, serial, 5*time.Second, func(s androidState) bool {
			return s.wake == wakeAwake && s.lock == lockLocked
		})
		if err != nil {
			return androidState{}, fmt.Errorf("wait for interactive Android lockscreen: %w", err)
		}
		state = nextState
	}
	if state.lock != lockLocked {
		return androidState{}, errors.New("Android lockscreen is not confirmed")
	}
	// Generic strategy deliberately does not toggle POWER. Vendor-specific AOD
	// transitions belong to a dedicated strategy such as Xiaomi MIUI.
	if state.aod == aodVisible {
		return androidState{}, errors.New("AOD is visible; select a vendor-specific unlock strategy")
	}
	return state, nil
}

type miuiStrategy struct{}

func (miuiStrategy) Info() StrategyInfo {
	return StrategyInfo{
		ID: StrategyXiaomiMIUI, Name: "Xiaomi MIUI",
		Description: "识别 MIUI AOD，并在需要时通过第二次 POWER 进入正常锁屏。",
	}
}

func (miuiStrategy) ActivateLockscreen(ctx context.Context, e *Executor, serial string, state androidState) (androidState, error) {
	return e.activateMIUILockscreen(ctx, serial, state)
}
