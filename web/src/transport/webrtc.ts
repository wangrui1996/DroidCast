import type { ControlEvent,TransportClient,VideoPacket } from './types';
import { apiUrl } from '../config/runtime';
export class WebRTCClient implements TransportClient {
 private pc?:RTCPeerConnection; private dc?:RTCDataChannel; private callback?:(p:VideoPacket)=>void;
 async connect(){this.pc=new RTCPeerConnection();this.pc.addTransceiver('video',{direction:'recvonly'});this.dc=this.pc.createDataChannel('control');this.pc.ontrack=e=>{const video=e.track; // Browser-native WebRTC decoder path; UI can attach the remote stream separately.
  const stream=e.streams[0];window.dispatchEvent(new CustomEvent('remote-video-stream',{detail:stream}));void video;};
 const offer=await this.pc.createOffer();await this.pc.setLocalDescription(offer);await new Promise<void>(resolve=>{if(this.pc!.iceGatheringState==='complete')resolve();else this.pc!.addEventListener('icegatheringstatechange',()=>{if(this.pc!.iceGatheringState==='complete')resolve();});});
 const res=await fetch(apiUrl('webrtc/offer'),{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({type:'offer',sdp:this.pc.localDescription?.sdp})});if(!res.ok)throw new Error('WebRTC signaling failed');const answer=await res.json();await this.pc.setRemoteDescription(answer);}
 async disconnect(){this.dc?.close();this.pc?.close();}
 sendControl(event:ControlEvent){if(this.dc?.readyState==='open')this.dc.send(JSON.stringify(event));}
 onVideoPacket(cb:(p:VideoPacket)=>void){this.callback=cb;void this.callback;}
}
