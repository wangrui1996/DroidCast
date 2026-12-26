import { computed, onBeforeUnmount, onMounted, ref, watch, type Ref } from 'vue';

const MOBILE_QUERY = '(max-width: 767px), (hover: none) and (pointer: coarse)';

/** Keep the projection dimensions stable while the on-screen keyboard shrinks
 * the visual viewport. Only the overlay position follows the visible area. */
export function useVisualViewport(active: Readonly<Ref<boolean>>, inputOpen: Readonly<Ref<boolean>>) {
  const media = window.matchMedia(MOBILE_QUERY);
  const mobile = ref(media.matches);
  const viewport = ref({ left: 0, top: 0, width: 0, height: 0, stageHeight: 0 });
  let baselineWidth = 0;
  let baselineHeight = 0;
  let dismissalTimer: number | undefined;
  let dismissing = false;

  function update() {
    mobile.value = media.matches;
    if (!active.value || !mobile.value) {
      baselineWidth = baselineHeight = 0;
      dismissing = false;
      return;
    }
    const visual = window.visualViewport;
    // Do not counteract intentional pinch zoom.
    const unscaled = !visual || Math.abs(visual.scale - 1) < 0.02;
    const width = unscaled && visual ? visual.width : document.documentElement.clientWidth;
    const height = unscaled && visual ? visual.height : window.innerHeight;
    if (!width || !height) return;
    const orientationChanged = Math.abs(baselineWidth - width) > 48;
    if (dismissing && height >= baselineHeight - 2) dismissing = false;
    if (!baselineHeight || (!inputOpen.value && !dismissing) || orientationChanged) {
      baselineWidth = width;
      baselineHeight = height;
    } else {
      baselineHeight = Math.max(baselineHeight, height);
    }

    viewport.value = {
      left: unscaled ? visual?.offsetLeft ?? 0 : 0,
      top: unscaled ? visual?.offsetTop ?? 0 : 0,
      width,
      height,
      stageHeight: Math.max(height, baselineHeight),
    };
  }

  const style = computed(() => {
    if (!active.value || !mobile.value || !viewport.value.width) return undefined;
    const value = viewport.value;
    return {
      '--remote-left': `${value.left}px`,
      '--remote-top': `${value.top}px`,
      '--remote-width': `${value.width}px`,
      '--remote-stage-height': `${value.stageHeight}px`,
      '--remote-keyboard-offset': `${Math.max(0, value.stageHeight - value.height)}px`,
    };
  });

  watch(active, update, { flush: 'sync' });
  watch(inputOpen, (open, previous) => {
    if (dismissalTimer !== undefined) window.clearTimeout(dismissalTimer);
    dismissing = previous && !open && active.value;
    if (dismissing) {
      // Soft keyboard dismissal animates after blur. Keep the stage stable
      // until the visual viewport returns, with a timeout for other resizes.
      dismissalTimer = window.setTimeout(() => { dismissing = false; update(); }, 600);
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
    if (dismissalTimer !== undefined) window.clearTimeout(dismissalTimer);
    media.removeEventListener('change', update);
    window.removeEventListener('resize', update);
    window.visualViewport?.removeEventListener('resize', update);
    window.visualViewport?.removeEventListener('scroll', update);
  });

  return { mobile, style };
}
