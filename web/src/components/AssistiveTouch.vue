<script setup lang="ts">
import {ref} from 'vue';const emit=defineEmits<{control:[event:unknown]}>();const open=ref(false);const x=ref(0);const y=ref(0);let drag:{sx:number;sy:number;x:number;y:number;moved:boolean}|undefined;
function down(e:PointerEvent){const el=e.currentTarget as HTMLElement;el.setPointerCapture(e.pointerId);drag={sx:e.clientX,sy:e.clientY,x:x.value,y:y.value,moved:false};}
function move(e:PointerEvent){if(!drag)return;const dx=e.clientX-drag.sx,dy=e.clientY-drag.sy;if(Math.hypot(dx,dy)>5)drag.moved=true;if(drag.moved){x.value=Math.max(-window.innerWidth/2,Math.min(window.innerWidth/2,drag.x+dx));y.value=Math.max(-window.innerHeight/2,Math.min(window.innerHeight/2,drag.y+dy));}}
function up(){if(drag&&!drag.moved)open.value=!open.value;drag=undefined;}
function action(name:string){emit('control',{type:'system',action:name});open.value=false;}
</script>
<template><div class="assistive" :style="{transform:`translate(${x}px,${y}px)`}" @pointerdown="down" @pointermove="move" @pointerup="up" @pointercancel="up"><span class="dot"></span><div v-if="open" class="menu" @pointerdown.stop><button v-for="a in [{n:'返回',v:'back'},{n:'主页',v:'home'},{n:'最近任务',v:'recent'},{n:'电源',v:'power'},{n:'音量+',v:'volume_up'},{n:'音量-',v:'volume_down'},{n:'键盘',v:'keyboard'},{n:'全屏',v:'fullscreen'},{n:'关闭',v:'close'}]" :key="a.v" @click="a.v==='close'?open=false:action(a.v)">{{a.n}}</button></div></div></template>
