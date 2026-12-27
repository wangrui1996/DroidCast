import { computed, onBeforeUnmount, ref } from 'vue';

export interface UnlockState { status: string; reason?: string }

export function useDeviceUnlock() {
  const enabled = ref(false);
  const result = ref<UnlockState>();
  const pending = ref(false);
  const success = ref(false);
  let timer: number | undefined;
  const busy = computed(() => pending.value ||
    ['preparing', 'unlocking', 'verifying'].includes(result.value?.status ?? ''));
  const sensitive = computed(() => busy.value || ['failed', 'suspended'].includes(result.value?.status ?? ''));
  const delay = computed(() => busy.value ? 400 : 3000);
  const message = computed(() => {
    if (busy.value) return '正在解锁…';
    if (success.value) return '设备已解锁';
    if (result.value?.reason === 'result_unknown') return '可能已输入部分 PIN，请先核对再手动输入';
    if (result.value?.status === 'suspended') return '一键解锁已暂停，请手动解锁或联系管理员';
    if (result.value?.status === 'failed') return '解锁失败，请在手机密码界面使用「输入」';
    return '';
  });

  function begin() {
    pending.value = true;
    success.value = false;
    result.value = undefined;
    window.clearTimeout(timer);
    timer = window.setTimeout(() => { pending.value = false; }, 1500);
  }
  function update(available: boolean, next?: UnlockState) {
    enabled.value = available;
    if (!available) next = undefined;
    if (pending.value && !next && available) return;
    pending.value = false;
    if (next?.status === 'unlocked' && result.value?.status !== 'unlocked') {
      window.clearTimeout(timer);
      success.value = true;
      timer = window.setTimeout(() => { success.value = false; }, 2500);
    } else if (next?.status !== 'unlocked') success.value = false;
    result.value = next;
  }
  function reset() {
    window.clearTimeout(timer);
    update(false);
  }
  onBeforeUnmount(reset);
  return { enabled, busy, sensitive, delay, message, begin, update, reset };
}
