import { computed, ref } from 'vue';

export interface ScreenState {
  power: string;
  lock: string;
}
export interface UnlockState { status: string; reason?: string }

// Presentation only. Manual input always uses KeyboardPanel and the normal control channel.
export function useDeviceUnlock() {
  const screen = ref<ScreenState>();
  const result = ref<UnlockState>();
  const busy = computed(() => ['preparing', 'unlocking', 'verifying'].includes(result.value?.status ?? ''));
  const fallback = computed(() => ['failed', 'suspended', 'manual'].includes(result.value?.status ?? ''));
  const sensitive = computed(() => screen.value?.lock !== 'unlocked' &&
    (screen.value?.lock === 'locked' || fallback.value || busy.value));
  const delay = computed(() => busy.value ? 500 : sensitive.value ? 1000 : 3000);
  const message = computed(() => {
    if (busy.value) return '正在自动解锁';
    if (!sensitive.value || screen.value?.power === 'asleep') return '';
    if (result.value?.reason === 'result_unknown') return '可能已输入部分 PIN，请先核对再手动输入';
    return fallback.value ? '请在手机密码界面使用「输入」手动解锁' : '设备已锁定';
  });
  function update(v?: ScreenState, r?: UnlockState) {
    screen.value = v;
    result.value = r;
  }
  return { busy, sensitive, delay, message, update, reset: () => update() };
}
