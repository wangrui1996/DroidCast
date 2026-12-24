<script setup lang="ts">
import { ref } from 'vue';
const emit = defineEmits<{ control: [event: unknown] }>();
const open = ref(false), x = ref(0), y = ref(0);
let drag: { sx:number; sy:number; x:number; y:number; moved:boolean } | undefined;
const actions = [
  { n:'返回', v:'back', icon:'‹' }, { n:'主页', v:'home', icon:'⌂' },
  { n:'多任务', v:'recent', icon:'▢' }, { n:'音量+', v:'volume_up', icon:'＋' },
  { n:'音量−', v:'volume_down', icon:'−' }, { n:'电源', v:'power', icon:'⏻' },
  { n:'键盘', v:'keyboard', icon:'⌨' }, { n:'全屏', v:'fullscreen', icon:'⛶' },
];
function action(name:string) { emit('control',{type:'system',action:name}); open.value=false; }
function down(e:PointerEvent) {
  (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
  drag={sx:e.clientX,sy:e.clientY,x:x.value,y:y.value,moved:false};
}
function move(e:PointerEvent) {
  if(!drag)return;
  const dx=e.clientX-drag.sx,dy=e.clientY-drag.sy;
  if(Math.hypot(dx,dy)>5)drag.moved=true;
  if(!drag.moved)return;
  const r=(e.currentTarget as HTMLElement).getBoundingClientRect();
  const maxX=Math.max(0,(innerWidth-r.width)/2),maxY=Math.max(0,(innerHeight-r.height)/2);
  x.value=Math.max(-maxX,Math.min(maxX,drag.x+dx));
  y.value=Math.max(-maxY,Math.min(maxY,drag.y+dy));
}
function up(){if(drag&&!drag.moved)open.value=!open.value;drag=undefined;}
</script>
<template>
  <aside class="remote-controls" aria-label="设备控制">
    <div class="desktop-controls">
      <button v-for="a in actions" :key="a.v" class="control-button" type="button" :title="a.n" @click="action(a.v)">
        <span class="control-icon" aria-hidden="true">{{a.icon}}</span><span>{{a.n}}</span>
      </button>
    </div>
    <div class="mobile-assistive" :style="{transform:`translate(${x}px,${y}px)`}"
      @pointerdown="down" @pointermove="move" @pointerup="up" @pointercancel="up">
      <button type="button" class="assistive-trigger" :aria-expanded="open" aria-label="打开设备控制菜单" ><span class="assistive-dot"/></button>
      <div v-if="open" class="mobile-control-menu" @pointerdown.stop>
        <button v-for="a in actions" :key="a.v" type="button" @click="action(a.v)"><span>{{a.icon}}</span>{{a.n}}</button>
      </div>
    </div>
  </aside>
</template>

