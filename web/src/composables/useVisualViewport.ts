import { computed, onBeforeUnmount, onMounted, ref, watch, type Ref } from 'vue';

const MOBILE_QUERY = '(max-width: 767px), (hover: none) and (pointer: coarse)';
const KEYBOARD_DISMISS_TIMEOUT = 600;
const ENTRY_SETTLE_MS = 1000;
const EPSILON = 2;

interface StageSize {
  width: number;
  height: number;
}

export interface ViewportRect extends StageSize {
  left: number;
  top: number;
}

type Layout = { mode: 'normal' } | {
  mode: 'panned' | 'keyboard';
  rect: ViewportRect;
  keyboardOffset: number;
};

function readVisualViewport(): ViewportRect | undefined {
  const visual = window.visualViewport;
  if (!visual || Math.abs(visual.scale - 1) >= 0.02) return undefined;
  const rect = {
    left: Math.max(0, visual.offsetLeft),
    top: Math.max(0, visual.offsetTop),
    width: visual.width,
    height: visual.height,
  };
  return Object.values(rect).every(Number.isFinite) && rect.width > 0 && rect.height > 0
    ? rect : undefined;
}

function sameRect(a: ViewportRect, b: ViewportRect): boolean {
  return Math.abs(a.left - b.left) < 1 && Math.abs(a.top - b.top) < 1 &&
    Math.abs(a.width - b.width) < 1 && Math.abs(a.height - b.height) < 1;
}

function isPanned(rect: ViewportRect): boolean {
  return rect.left >= EPSILON || rect.top >= EPSILON;
}

/**
 * CSS owns the aligned projection size (100dvh). When the unzoomed visual
 * viewport is panned away from the layout origin, fit the entire image to
 * that visible rectangle instead of clipping its top/left. A remote
 * keyboard session alone freezes the pre-keyboard projection dimensions.
 */
export function useVisualViewport(
  active: Readonly<Ref<boolean>>,
  inputOpen: Readonly<Ref<boolean>>,
  stage: Readonly<Ref<HTMLElement | undefined>>,
) {
  const media = window.matchMedia(MOBILE_QUERY);
  const mobile = ref(media.matches);
  const layout = ref<Layout>({ mode: 'normal' });
  // The shell may retain CSS sizing while the image uses a conservative
  // visible rectangle, even when the viewport origin is aligned.
  const visibleViewport = ref<ViewportRect>();
  function setVisibleViewport(next?: ViewportRect) {
    const current = visibleViewport.value;
    if (current && next && sameRect(current, next)) return;
    visibleViewport.value = next;
  }
  let baseline: StageSize | undefined;
  let retainedFitBounds: ViewportRect | undefined;
  let dismissalTimer: number | undefined;
  let entryFrame: number | undefined;
  // A closing keyboard can leave the last visualViewport snapshot behind.
  // Do not reuse that snapshot as a normal-page pan after the fallback.
  let dismissedSnapshot: ViewportRect | undefined;

  function setLayout(next: Layout) {
    const current = layout.value;
    if (current.mode === next.mode && (current.mode === 'normal' ||
        (next.mode !== 'normal' && sameRect(current.rect, next.rect) &&
          Math.abs(current.keyboardOffset - next.keyboardOffset) < 1))) return;
    layout.value = next;
  }

  function clearKeyboard() {
    if (dismissalTimer !== undefined) window.clearTimeout(dismissalTimer);
    dismissalTimer = undefined;
    baseline = undefined;
    retainedFitBounds = undefined;
  }

  function reset() {
    clearKeyboard();
    dismissedSnapshot = undefined;
    if (entryFrame !== undefined) window.cancelAnimationFrame(entryFrame);
    entryFrame = undefined;
    setVisibleViewport();
    setLayout({ mode: 'normal' });
  }

  function captureStage(): StageSize {
    const rect = stage.value?.getBoundingClientRect();
    return {
      width: rect?.width || document.documentElement.clientWidth,
      height: rect?.height || window.innerHeight,
    };
  }

  function captureKeyboardBaseline() {
    const box = stage.value?.getBoundingClientRect();
    baseline = captureStage();
    keyboardLayoutWidth = document.documentElement.clientWidth;
    const visual = visibleViewport.value;
    retainedFitBounds = undefined;
    if (!box || !visual) return;
    const left = Math.max(box.left, visual.left);
    const top = Math.max(box.top, visual.top);
    const width = Math.min(box.right, visual.left + visual.width) - left;
    const height = Math.min(box.bottom, visual.top + visual.height) - top;
    if (width > 0 && height > 0) {
      retainedFitBounds = { left: left - box.left, top: top - box.top, width, height };
    }
  }

  function updateNormal(visual: ViewportRect | undefined) {
    if (dismissedSnapshot && visual && sameRect(dismissedSnapshot, visual)) {
      setVisibleViewport();
      setLayout({ mode: 'normal' });
      return;
    }
    dismissedSnapshot = undefined;
    setVisibleViewport(visual);

    // A height-only snapshot can be stale after device selection/login.
    // Keep CSS in charge when the visual and layout origins are aligned.
    // A nonzero origin, however, would actually clip the projection.
    if (!visual || !isPanned(visual)) {
      setLayout({ mode: 'normal' });
      return;
    }
    setLayout({ mode: 'panned', rect: visual, keyboardOffset: 0 });
  }

  function update() {
    mobile.value = media.matches;
    if (!active.value || !mobile.value) {
      reset();
      return;
    }
    if (!stage.value) return;
    const visual = readVisualViewport();
    if (!inputOpen.value && dismissalTimer === undefined) {
      updateNormal(visual);
      return;
    }

    if (!baseline) captureKeyboardBaseline();
    if (!baseline) return;
    const layoutWidth = document.documentElement.clientWidth;
    const height = visual?.height ?? window.innerHeight;
    const left = visual?.left ?? 0;
    const top = visual?.top ?? 0;
    if (!height) return;

    // Rotation during input must not retain the previous orientation.
    // Compare with layout width captured separately from any panned size.
    if (Math.abs(keyboardLayoutWidth - layoutWidth) > 48) {
      if (!inputOpen.value) {
        clearKeyboard();
        updateNormal(visual);
        return;
      }
      keyboardLayoutWidth = layoutWidth;
      baseline = { width: layoutWidth, height: window.innerHeight };
      retainedFitBounds = undefined;
    }
    if (!inputOpen.value && height >= baseline.height - EPSILON) {
      clearKeyboard();
      updateNormal(visual);
      return;
    }

    const stageHeight = Math.max(baseline.height, height);
    // Keep the pre-keyboard image bounds, not the shrunken keyboard viewport.
    // The previous fit can be smaller than the CSS shell (e.g. after login).
    setVisibleViewport(retainedFitBounds ? {
      ...retainedFitBounds, left: left + retainedFitBounds.left, top: top + retainedFitBounds.top,
    } : undefined);
    setLayout({
      mode: 'keyboard',
      rect: { left, top, width: baseline.width, height: stageHeight },
      keyboardOffset: Math.max(0, stageHeight - height),
    });
  }

  let keyboardLayoutWidth = 0;
  const keyboardActive = computed(() => layout.value.mode === 'keyboard');
  const style = computed(() => {
    const value = layout.value;
    if (value.mode === 'normal') return undefined;
    return {
      '--remote-left': `${value.rect.left}px`,
      '--remote-top': `${value.rect.top}px`,
      '--remote-width': `${value.rect.width}px`,
      '--remote-stage-height': `${value.rect.height}px`,
      '--remote-keyboard-offset': `${value.keyboardOffset}px`,
    };
  });

  function settleEntry() {
    if (entryFrame !== undefined) window.cancelAnimationFrame(entryFrame);
    if (!active.value || !mobile.value || !stage.value) {
      entryFrame = undefined;
      return;
    }
    // Start immediately after the projection DOM mounts, then sample during
    // browser chrome/focus animations. Events handle subsequent changes.
    // Some initial updates arrive without a visualViewport resize event.
    const until = performance.now() + ENTRY_SETTLE_MS;
    const frame = () => {
      entryFrame = undefined;
      if (!active.value || !mobile.value || !stage.value) return;
      update();
      if (performance.now() < until) entryFrame = window.requestAnimationFrame(frame);
    };
    update();
    entryFrame = window.requestAnimationFrame(frame);
  }

  watch(active, reset, { flush: 'sync' });
  watch([active, stage], settleEntry, { flush: 'post' });
  watch(inputOpen, (open, previous) => {
    if (dismissalTimer !== undefined) window.clearTimeout(dismissalTimer);
    dismissalTimer = undefined;
    if (!active.value || !mobile.value) {
      reset();
      return;
    }
    if (open) {
      dismissedSnapshot = undefined;
      // Capture before the input gains focus (same user gesture).
      if (!baseline) captureKeyboardBaseline();
    } else if (previous && baseline) {
      dismissalTimer = window.setTimeout(() => {
        dismissedSnapshot = readVisualViewport();
        clearKeyboard();
        update();
      }, KEYBOARD_DISMISS_TIMEOUT);
    }
    update();
  }, { flush: 'sync' });

  onMounted(() => {
    media.addEventListener('change', update);
    window.addEventListener('resize', update);
    window.addEventListener('scroll', update, { passive: true });
    window.addEventListener('pageshow', settleEntry);
    window.visualViewport?.addEventListener('resize', update);
    window.visualViewport?.addEventListener('scroll', update);
    update();
  });
  onBeforeUnmount(() => {
    reset();
    media.removeEventListener('change', update);
    window.removeEventListener('resize', update);
    window.removeEventListener('scroll', update);
    window.removeEventListener('pageshow', settleEntry);
    window.visualViewport?.removeEventListener('resize', update);
    window.visualViewport?.removeEventListener('scroll', update);
  });

  return { mobile, style, keyboardActive, visibleViewport };
}
