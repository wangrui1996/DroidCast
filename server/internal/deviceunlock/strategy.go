package deviceunlock

const (
	StrategyAuto       = "auto"
	StrategyXiaomiMIUI = "xiaomi_miui"
)

type StrategyInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Explicit Android PIN mode works on both strategies. The view-based fallback is MIUI-only.
type UnlockStrategy struct {
	StrategyInfo
	allowMissingPanelFields bool
}

var strategies = []UnlockStrategy{
	{StrategyInfo{StrategyAuto, "Android 通用", "确认系统锁屏后上滑，识别到数字 PIN 界面后输入。"}, false},
	{StrategyInfo{StrategyXiaomiMIUI, "Xiaomi MIUI", "系统锁屏缺少面板字段时可尝试一次上滑，输入前仍需确认数字 PIN 界面。"}, true},
}

func strategyFor(id string) (UnlockStrategy, bool) {
	for _, s := range strategies {
		if s.ID == id {
			return s, true
		}
	}
	return UnlockStrategy{}, false
}

func AvailableStrategies() []StrategyInfo {
	out := make([]StrategyInfo, 0, len(strategies))
	for _, s := range strategies {
		out = append(out, s.StrategyInfo)
	}
	return out
}

func IsKnownStrategy(id string) bool { _, ok := strategyFor(id); return ok }

func (s UnlockStrategy) canSwipe(v androidState) bool {
	return v.interactive() && (v.surface == closed || s.allowMissingPanelFields && v.surface == missingFields)
}

func (s UnlockStrategy) acceptsPIN(v androidState) bool {
	return v.interactive() && (v.surface == ready || s.ID == StrategyXiaomiMIUI && v.surface == miuiPIN)
}
