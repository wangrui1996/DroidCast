# DroidCast

DroidCast 是一个基于 scrcpy 的轻量级 Android 远程投屏与控制平台，支持私有化部署，无需安装额外客户端，通过浏览器即可远程操作 Android 设备。

## 功能特性

- [x] 支持手机端和桌面端浏览器远程投屏与控制
- [x] 支持实时视频、音频播放及远程文本输入
- [x] 支持投屏画质设置及全屏显示
- [x] 支持 WebSocket 和 WebRTC 传输方式
- [x] 支持 USB 和无线 ADB 连接及局域网设备发现
- [x] 支持多设备管理、设备切换及默认设备设置
- [x] 支持配置锁屏 PIN 密码及一键自动解锁（含 Xiaomi MIUI）
- [x] 支持用户注册、登录及账号管理
- [x] 支持用户设备访问权限及投屏画质限制
- [x] 支持注册邮箱验证码及邮件发送服务配置
- [x] 支持 ADB 密钥管理
- [x] 支持 Docker 部署
- [x] 支持 Windows x64 和 Linux x64 原生部署（无需 Docker）

## 快速部署

```bash
git clone https://github.com/wangrui1996/DroidCast.git
cd DroidCast
docker compose up -d --build
```

启动后，通过浏览器访问 Docker Compose 配置的服务端口即可使用。请确保 Android 设备已开启 ADB 调试。

## 安装与使用教程

详细的安装部署、设备连接及使用说明，请参考：[DroidCast 安装与使用教程](https://wangjui.com/archives/1798342402351)。

## 技术栈

Go · Vue 3 · TypeScript · SQLite · scrcpy · ADB

## 致谢

- [scrcpy](https://github.com/Genymobile/scrcpy)
- [Pion WebRTC](https://github.com/pion/webrtc)
- [Vue.js](https://github.com/vuejs/core)
