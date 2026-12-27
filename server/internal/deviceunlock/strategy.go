package deviceunlock

import (
	"context"
	"errors"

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
	return e.activate(ctx, serial, state, false)
}

type miuiStrategy struct{}

func (miuiStrategy) Info() StrategyInfo {
	return StrategyInfo{
		ID: StrategyXiaomiMIUI, Name: "Xiaomi MIUI",
		Description: "识别 MIUI AOD，并在需要时通过第二次 POWER 进入正常锁屏。",
	}
}

func (miuiStrategy) ActivateLockscreen(ctx context.Context, e *Executor, serial string, state androidState) (androidState, error) {
	return e.activate(ctx, serial, state, true)
}

// Both strategies consume the refreshed state. Only Xiaomi devices with a
// second, current AOD observation may receive the toggle operation.
func (e *Executor) activate(ctx context.Context, serial string, state androidState, miui bool) (androidState, error) {
	if state.lock == lockUnlocked || state.interactive() {
		return state, nil
	}
	var err error
	if state.wake == Asleep || state.wake == Dozing {
		if err = e.keyevent(ctx, serial, "224"); err != nil {
			return state, err
		}
		state, err = e.waitFor(ctx, serial, miui, 5*time.Second, func(s androidState) bool {
			return s.lock == lockUnlocked || s.interactive() || miui && s.aod && (s.wake == Awake || s.wake == Dozing)
		})
		if err != nil {
			return state, err
		}
	}
	if state.lock == lockUnlocked || state.interactive() {
		return state, nil
	}
	if miui && state.aod {
		if err = waitContext(ctx, 250*time.Millisecond); err != nil {
			return state, err
		}
		state, err = e.inspect(ctx, serial, Unknown, true)
		if err != nil {
			return state, err
		}
		if state.lock == lockUnlocked || state.interactive() {
			return state, nil
		}
		if (state.wake == Awake || state.wake == Dozing) && state.aod && state.lock == lockLocked && state.secure && state.clear {
			if err = e.keyevent(ctx, serial, "26"); err != nil {
				return state, err
			}
			return e.waitFor(ctx, serial, true, 5*time.Second, func(s androidState) bool { return s.lock == lockUnlocked || s.interactive() })
		}
	}
	return state, errors.New("lockscreen not interactive")
}
