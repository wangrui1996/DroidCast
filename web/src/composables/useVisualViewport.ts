import { onBeforeUnmount, onMounted, ref, watch, type Ref } from 'vue';

const MOBILE_QUERY = '(max-width: 767px), (hover: none) and (pointer: coarse)';
const KEYBOARD_DISMISS_TIMEOUT = 600;

interface StageSize {
  width: number;
  height: number;
}

/**
 * Normal projection is sized exclusively by CSS (100dvh). Capture its actual
 * rendered size only when opening the remote keyboard, so a stale visual
 * viewport from login/device selection can never pin the initial projection.
 */
export function useVisualViewport(
  active: Readonly<Ref<boolean>>,
  inputOpen: Readonly<Ref<boolean>>,
  stage: Readonly<Ref<HTMLElement | undefined>>,
) {
  const media = window.matchMedia(MOBILE_QUERY);
  const mobile = ref(media.matches);
  const style = ref<Record<string, string>>();
  let baseline: StageSize | undefined;
  let dismissalTimer: number | undefined;

  function clearKeyboardLayout() {
    if (dismissalTimer !== undefined) window.clearTimeout(dismissalTimer);
    dismissalTimer = undefined;
    baseline = undefined;
    style.value = undefined;
  }

  function captureStage(): StageSize {
    const rect = stage.value?.getBoundingClientRect();
    return {
      width: rect?.width || document.documentElement.clientWidth,
      height: rect?.height || window.innerHeight,
    };
  }

  function update() {
    mobile.value = media.matches;
    if (!active.value || !mobile.value) {
      clearKeyboardLayout();
      return;
    }
    // No visualViewport measurements or pixel overrides during normal
    // projection: CSS reacts to browser chrome and page layout automatically.
    if (!inputOpen.value && dismissalTimer === undefined) {
      clearKeyboardLayout();
      return;
    }

    if (!baseline) baseline = captureStage();
    const visual = window.visualViewport;
    // Do not counteract intentional pinch zoom.
    const unscaled = !visual || Math.abs(visual.scale - 1) < 0.02;
    const layoutWidth = document.documentElement.clientWidth;
    const width = unscaled && visual ? visual.width : layoutWidth;
    const height = unscaled && visual ? visual.height : window.innerHeight;
    const left = unscaled ? visual?.offsetLeft ?? 0 : 0;
    const top = unscaled ? visual?.offsetTop ?? 0 : 0;
    if (!width || !height) return;

    // A rotated layout needs a new baseline, not the dimensions of the
    // previous orientation. During dismissal CSS can take over immediately.
    if (Math.abs(baseline.width - layoutWidth) > 48) {
      if (!inputOpen.value) {
        clearKeyboardLayout();
        return;
      }
      baseline = { width: layoutWidth, height: window.innerHeight };
    }

    if (!inputOpen.value && height >= baseline.height - 2 &&
        Math.abs(left) < 2 && Math.abs(top) < 2) {
      clearKeyboardLayout();
      return;
    }

    const stageHeight = Math.max(baseline.height, height);
    style.value = {
      '--remote-left': `${left}px`,
      '--remote-top': `${top}px`,
      '--remote-width': `${baseline.width}px`,
      '--remote-stage-height': `${stageHeight}px`,
      '--remote-keyboard-offset': `${Math.max(0, stageHeight - height)}px`,
    };
  }

  // Switching pages only clears transient keyboard state. It never samples
  // the visual viewport before Vue mounts the new projection DOM.
  watch(active, clearKeyboardLayout, { flush: 'sync' });
  watch(inputOpen, (open, previous) => {
    if (dismissalTimer !== undefined) window.clearTimeout(dismissalTimer);
    dismissalTimer = undefined;
    if (!active.value || !mobile.value) {
      clearKeyboardLayout();
      return;
    }
    if (open) {
      // Synchronous capture: the caller focuses the input immediately after
      // setting inputOpen, before the browser can shrink the viewport.
      if (!baseline) baseline = captureStage();
    } else if (previous && baseline) {
      // Keep the projection fixed during the keyboard closing animation.
      // If browser chrome changes too, the timeout hands sizing back to CSS.
      dismissalTimer = window.setTimeout(clearKeyboardLayout, KEYBOARD_DISMISS_TIMEOUT);
    }
    update();
  }, { flush: 'sync' });

  onMounted(() => {
    media.addEventListener('change', update);
    window.addEventListener('resize', update);
    window.visualViewport?.addEventListener('resize', update);
    window.visualViewport?.addEventListener('scroll', update);
    update();
  });
  onBeforeUnmount(() => {
    clearKeyboardLayout();
    media.removeEventListener('change', update);
    window.removeEventListener('resize', update);
    window.visualViewport?.removeEventListener('resize', update);
    window.visualViewport?.removeEventListener('scroll', update);
  });

  return { mobile, style };
}
