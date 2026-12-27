import { computed, ref } from 'vue';
import type { ControlEvent } from '../transport/types';

export interface ScreenState {
  power: string;
  lock: string;
  panel: string;
  videoHidden: boolean;
  resuming: boolean;
  manualInputAvailable: boolean;
  ticket?: string;
}
export interface UnlockState { status: string; reason?: string }

const messages: Record<string, string> = {
  state_unknown: '无法读取锁屏状态，请在手机上确认。',
  unsupported_panel: '当前解锁方式不是数字 PIN，请在手机上完成解锁。',
  unsafe_window: '无法确认锁屏窗口是否被遮挡，请在手机上检查。',
  activation_failed: '无法唤醒锁屏，请点亮手机。',
  panel_unconfirmed: '未识别到系统 PIN 输入界面。',
  panel_changed: '输入界面已变化，已停止操作。',
  timeout: '检测超时，请检查设备连接。',
  boot_changed: '设备已重启。请在手机上解锁，并联系管理员恢复自动解锁。',
  result_unknown: '可能已输入部分 PIN。请在手机上检查并完成解锁，避免重复输入。',
  config_error: '无法读取解锁配置。',
  claim_denied: '本次自动解锁未获授权，请检查设备设置。',
  session_changed: '设备连接已变化，请重新确认。',
  identity_unknown: '无法确认当前设备身份。',
  unknown_strategy: '请联系管理员检查解锁策略。',
  configuration_changed: '解锁设置已变化，请重新确认。',
};

export function useDeviceUnlock(send: (event: ControlEvent) => void) {
  const screen = ref<ScreenState>();
  const result = ref<UnlockState>();
  const hidden = ref(false);
  const opened = ref(false);
  let waitingForPanel = false;
  const requested = ref(false);
  const submitting = ref(false);
  const notice = ref('');
  let until = 0;
  const busy = computed(() => !!screen.value?.videoHidden ||
    ['preparing', 'unlocking', 'verifying'].includes(result.value?.status ?? ''));
  const locked = computed(() => screen.value?.lock === 'locked');
  const warning = computed(() => ['failed', 'suspended'].includes(result.value?.status ?? '') &&
    screen.value?.lock !== 'unlocked' && screen.value?.power !== 'asleep');
  const relevant = computed(() => opened.value || busy.value || locked.value || warning.value || requested.value ||
    submitting.value || !!screen.value?.resuming);
  const visible = computed(() => relevant.value && (!hidden.value || busy.value));
  const keypad = computed(() => requested.value && !busy.value && !submitting.value &&
    screen.value?.manualInputAvailable && !!screen.value.ticket);
  const delay = computed(() => busy.value || requested.value || submitting.value || screen.value?.resuming
    ? 500 : relevant.value ? 1000 : 3000);
  const title = computed(() => {
    if (submitting.value) return '正在验证 PIN';
    if (busy.value) return requested.value ? '正在停止自动解锁' : '正在自动解锁';
    if (screen.value?.resuming && !locked.value && !warning.value) return '正在恢复投屏';
    if (keypad.value) return '输入设备 PIN';
    if (warning.value) return result.value?.status === 'failed' ? '解锁失败' : '自动解锁已暂停';
    return requested.value ? '请手动解锁' : '设备已锁定';
  });
  const detail = computed(() => {
    if (notice.value) return notice.value;
    if (busy.value || submitting.value) return '为保护隐私，输入期间画面可能暂停。';
    if (keypad.value) return '请确认手机输入框为空，再提交一次。';
    if (warning.value && (!requested.value || result.value?.reason === 'result_unknown'))
      return messages[result.value?.reason ?? ''] ?? '请在手机上完成解锁。';
    if (screen.value?.resuming && !locked.value) return '正在等待新画面。若长时间没有恢复，请重新连接。';
    switch (screen.value?.panel) {
      case 'lockscreen': return '请暂时隐藏提示，在投屏画面上向上滑动，打开密码界面。';
      case 'pattern': return '请在手机上绘制解锁图案。';
      case 'password': return '请在手机上输入锁屏密码。';
      case 'pin': return requested.value ? '正在确认输入界面，请稍候。' : '可以手动输入 PIN，或直接在手机上解锁。';
      default: return '暂未确认 PIN 输入界面，请在手机上完成解锁。';
    }
  });
  function reset() {
    screen.value = result.value = undefined;
    waitingForPanel = false;
    opened.value = hidden.value = requested.value = submitting.value = false;
    notice.value = '';
    until = 0;
  }
  function update(v?: ScreenState, r?: UnlockState) {
    if (!v && !r) { reset(); return; }
    if (v?.lock === 'unlocked' && !v.videoHidden && !['preparing','unlocking','verifying'].includes(r?.status ?? '')) reset();
    if (r?.reason === 'result_unknown' || r?.status === 'failed' && submitting.value) {
      requested.value = submitting.value = false;
      notice.value = '';
    }
    if (waitingForPanel && ['pin', 'password', 'pattern'].includes(v?.panel ?? '')) {
      waitingForPanel = false;
      hidden.value = false;
    }
    if (v?.power === 'asleep') {
      hidden.value = requested.value = opened.value = false;
      waitingForPanel = false;
    }
    screen.value = v;
    result.value = r;
    if (submitting.value && !busy.value && Date.now() > until) {
      submitting.value = requested.value = false;
      notice.value = '未确认提交结果，请检查手机，勿重复提交。';
    } else if (requested.value && !submitting.value && !keypad.value && Date.now() > until && v?.panel === 'pin') {
      notice.value = '未获得输入权限，请在手机上完成解锁。';
    } else if (keypad.value) notice.value = '';
  }
  function takeOver() {
    hidden.value = false;
    requested.value = true;
    notice.value = '';
    until = Date.now() + 8000;
    send({ type: 'system', action: 'cancel_unlock' });
  }
  function submit(pin: string) {
    if (!keypad.value || !/^[0-9]{4,16}$/.test(pin)) return;
    submitting.value = true;
    until = Date.now() + 8000;
    send({ type: 'manual_pin', action: screen.value?.ticket, text: pin });
  }
  function dismiss() {
    waitingForPanel = screen.value?.panel === 'lockscreen';
    hidden.value = true;
    opened.value = requested.value = false;
  }
  const canRequest = computed(() => !submitting.value && !requested.value &&
    result.value?.reason !== 'result_unknown' && (busy.value || screen.value?.panel === 'pin'));
  return { screen, visible, busy, title, detail, delay, keypad, canRequest, requested, submitting,
    takeOver, submit, dismiss, update, reset, reopen: () => { opened.value = true; hidden.value = false; } };
}
