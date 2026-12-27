variable "ARCH" { default = "amd64" }
variable "IMAGE_NAME" { default = "wangjui/droidcast" }
variable "IMAGE_TAG" { default = "latest" }
variable "RELEASE_DIR" { default = "./release" }
variable "NODE_VERSION" { default = "22" }
variable "GO_VERSION" { default = "1.26" }
variable "SCRCPY_VERSION" { default = "2.7" }
variable "ADB_LINUX_URL" { default = "https://dl.google.com/android/repository/platform-tools-latest-linux.zip" }
variable "ADB_WINDOWS_URL" { default = "https://dl.google.com/android/repository/platform-tools-latest-windows.zip" }
variable "ADB_LINUX_SHA256" { default = "" }
variable "ADB_WINDOWS_SHA256" { default = "" }
group "default" { targets = ARCH == "amd64" ? ["windows-amd64", "linux", "image"] : ["linux", "image"] }
group "all" { targets = ARCH == "amd64" ? ["windows-amd64", "linux", "image"] : ["linux", "image"] }
group "native" { targets = ARCH == "amd64" ? ["windows-amd64", "linux"] : ["linux"] }
target "_common" {
  context = "."
  dockerfile = "Dockerfile"
  platforms = ["linux/${ARCH}"]
  args = {
    NODE_VERSION = NODE_VERSION
    GO_VERSION = GO_VERSION
    SCRCPY_VERSION = SCRCPY_VERSION
    ADB_LINUX_URL = ADB_LINUX_URL
    ADB_WINDOWS_URL = ADB_WINDOWS_URL
    ADB_LINUX_SHA256 = ADB_LINUX_SHA256
    ADB_WINDOWS_SHA256 = ADB_WINDOWS_SHA256
  }
}
target "windows-amd64" {
  inherits = ["_common"]
  target = "release-windows"
  platforms = ["linux/amd64"]
  output = ["type=local,dest=${RELEASE_DIR}/windows-amd64"]
}
target "linux" {
  inherits = ["_common"]
  target = "release-linux"
  output = ["type=local,dest=${RELEASE_DIR}/linux-${ARCH}"]
}
target "image" {
  inherits = ["_common"]
  target = "runtime"
  tags = ["${IMAGE_NAME}:${IMAGE_TAG}-${ARCH}"]
  output = ["type=docker"]
}
target "publish" {
  inherits = ["image"]
  output = ["type=registry"]
}
