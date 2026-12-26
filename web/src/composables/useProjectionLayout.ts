import { computed, onBeforeUnmount, ref, watch, type CSSProperties, type Ref } from 'vue';
import type { ViewportRect } from './useVisualViewport';

export interface FrameSize { width: number; height: number }

interface FrameRect extends FrameSize { left: number; top: number }

/**
 * Fit the complete source frame into the intersection of the stage and the
 * visible browser viewport. The result is relative to the stage. This is the
 * sole geometry used by both the foreground renderer and the touch surface.
 */
export function fitProjection(stage: ViewportRect, source: FrameSize, visible?: ViewportRect): FrameRect | undefined {
  const left = visible ? Math.max(stage.left, visible.left) : stage.left;
  const top = visible ? Math.max(stage.top, visible.top) : stage.top;
  const right = visible ? Math.min(stage.left + stage.width, visible.left + visible.width) : stage.left + stage.width;
  const bottom = visible ? Math.min(stage.top + stage.height, visible.top + visible.height) : stage.top + stage.height;
  const availableWidth = right - left;
  const availableHeight = bottom - top;
  if (availableWidth <= 0 || availableHeight <= 0 || source.width <= 0 || source.height <= 0) return undefined;
  const scale = Math.min(availableWidth / source.width, availableHeight / source.height);
  const width = source.width * scale;
  const height = source.height * scale;
  return {
    left: left - stage.left + (availableWidth - width) / 2,
    top: top - stage.top + (availableHeight - height) / 2,
    width, height,
  };
}

export function useProjectionLayout(
  stage: Readonly<Ref<HTMLElement | undefined>>,
  visibleViewport: Readonly<Ref<ViewportRect | undefined>>,
  shellStyle: Readonly<Ref<Record<string, string> | undefined>>,
) {
  const source = ref<FrameSize>();
  const frame = ref<FrameRect>();
  const uiInsets = ref<Record<string, string>>();
  let observer: ResizeObserver | undefined;
  let pendingFrame: number | undefined;

  function measure() {
    const box = stage.value?.getBoundingClientRect();
    const rect = box && { left: box.left, top: box.top, width: box.width, height: box.height };
    const next = rect && source.value ? fitProjection(rect, source.value, visibleViewport.value) : undefined;
    const current = frame.value;
    if (next === undefined || current === undefined ||
        (['left','top','width','height'] as const).some(key => Math.abs(current[key] - next[key]) > .1)) {
      frame.value = next;
    }
    const visible = visibleViewport.value;
    // Keep controls inside the same visible bounds,
    // even if the CSS shell is temporarily taller than the visual viewport.
    const nextInsets = rect && visible ? {
      '--remote-visible-left': `${Math.max(0, visible.left - rect.left)}px`,
      '--remote-visible-top': `${Math.max(0, visible.top - rect.top)}px`,
      '--remote-visible-right': `${Math.max(0, rect.left + rect.width - visible.left - visible.width)}px`,
      '--remote-visible-bottom': `${Math.max(0, rect.top + rect.height - visible.top - visible.height)}px`,
    } : undefined;
    if (JSON.stringify(uiInsets.value) !== JSON.stringify(nextInsets)) uiInsets.value = nextInsets;
  }

  function setSource(width: number, height: number) {
    if (!Number.isFinite(width) || !Number.isFinite(height) || width <= 0 || height <= 0) return;
    if (source.value?.width === width && source.value.height === height) return;
    source.value = { width, height };
  }
  function clearSource() {
    source.value = undefined;
    frame.value = undefined;
  }

  // ResizeObserver callbacks must not synchronously modify another observed
  // element's size (the mobile controls); coalesce layout writes per frame.
  function scheduleMeasure() {
    if (pendingFrame !== undefined) return;
    pendingFrame = window.requestAnimationFrame(() => {
      pendingFrame = undefined;
      measure();
    });
  }

  watch(stage, node => {
    observer?.disconnect();
    if (node) {
      observer = new ResizeObserver(scheduleMeasure);
      observer.observe(node);
    }
    scheduleMeasure();
  }, { flush: 'post' });
  // The stage can move without resizing. Measure after shell styles commit.
  watch([source, visibleViewport, shellStyle], scheduleMeasure, { flush: 'post' });
  onBeforeUnmount(() => {
    observer?.disconnect();
    if (pendingFrame !== undefined) window.cancelAnimationFrame(pendingFrame);
  });

  const style = computed<CSSProperties>(() => frame.value ? {
    left: `${frame.value.left}px`,
    top: `${frame.value.top}px`,
    width: `${frame.value.width}px`,
    height: `${frame.value.height}px`,
    visibility: 'visible',
  } : { visibility: 'hidden' });

  return { style, frame, setSource, clearSource, uiInsets };
}
