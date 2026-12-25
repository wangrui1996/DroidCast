import type { AndroidDevice } from '../api/devices';

export function deviceStatus(device: AndroidDevice): string {
  if (device.state === 'device') return '在线';
  if (device.state === 'unauthorized') return '待授权';
  if (device.state === 'identity_mismatch') return '身份不匹配';
  if (device.state === 'identity_unverified') return '身份待验证';
  return '离线';
}

export function deviceTone(device: AndroidDevice): string {
  if (device.state === 'device') return 'is-online';
  if (device.state === 'unauthorized' || device.state === 'identity_mismatch' || device.state === 'identity_unverified') return 'is-warning';
  return 'is-offline';
}

export function usbStatus(device: AndroidDevice): string {
  if (!device.usbSerial) return '未连接';
  if (device.usbState === 'device') return device.connectionType === 'usb' ? '已连接 · 当前使用' : '已连接 · 备用';
  if (device.usbState === 'unauthorized') return '已连接 · 待授权';
  if (device.usbState === 'identity_mismatch') return '身份不匹配';
  return '未连接';
}

export function tcpStatus(device: AndroidDevice): string {
  if (!device.tcpSerial) return '未配置';
  if (device.tcpState === 'device') return device.connectionType === 'tcp' ? '已连接 · 当前使用' : '已连接 · 备用';
  if (device.tcpState === 'unauthorized') return '已连接 · 待授权';
  if (device.tcpState === 'identity_mismatch') return '身份不匹配';
  if (device.connectionType === 'tcp' && device.state === 'device') return '已连接 · 当前使用';
  return '未连接';
}

export function connectionTone(status: string): string {
  if (status.includes('当前使用') || status.includes('备用')) return 'tone-online';
  if (status.includes('待授权') || status.includes('身份')) return 'tone-warning';
  return 'tone-muted';
}

