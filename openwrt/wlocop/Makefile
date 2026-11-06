include $(TOPDIR)/rules.mk

PKG_NAME:=wlocop
PKG_VERSION:=1.1.03
PKG_RELEASE:=1
PKG_MAINTAINER:=563617356
PKG_LICENSE:=MIT

# ===== 目标架构 (交叉编译) =====
# 默认按 OpenWrt 的 $(ARCH) 自动选择 (无需手动传参):
#   $(ARCH)=aarch64  -> GO_ARCH=arm64
#   $(ARCH)=arm      -> GO_ARCH=arm  GO_ARM=7   (armv8l / armv7l 等 32 位 ARM)
#   $(ARCH)=mips     -> GO_ARCH=mips  GO_MIPS=softfloat
#   $(ARCH)=mipsel   -> GO_ARCH=mipsle GO_MIPS=softfloat
#   $(ARCH)=x86_64   -> GO_ARCH=amd64  (x86 软路由)
# 仍可在 make 时手动覆盖, 例如: make package/wlocop/compile GO_ARCH=arm64
# (用 ?= + 空值兜底, 保证命令行传参优先于自动映射)
GO_OS:=linux
GO_ARCH:=
GO_ARM:=7
GO_MIPS:=softfloat

ifeq ($(ARCH),aarch64)
  GO_ARCH:=arm64
endif
ifeq ($(ARCH),arm)
  GO_ARCH:=arm
  GO_ARM:=7
endif
ifeq ($(ARCH),mips)
  GO_ARCH:=mips
  GO_MIPS:=softfloat
endif
ifeq ($(ARCH),mipsel)
  GO_ARCH:=mipsle
  GO_MIPS:=softfloat
endif
ifeq ($(ARCH),x86_64)
  GO_ARCH:=amd64
endif
# 兜底: ARCH 未识别时默认 arm/GO_ARM=7
ifeq ($(GO_ARCH),)
  GO_ARCH:=arm
  GO_ARM:=7
endif

include $(INCLUDE_DIR)/package.mk

define Package/wlocop
  SECTION:=net
  CATEGORY:=Network
  SUBMENU:=Web Servers/Proxies
  TITLE:=Apple WLOC 网络定位改写服务
  URL:=https://github.com/563617356
  DEPENDS:=+uhttpd
endef

define Package/wlocop/description
  在 OpenWrt 路由器上自签 CA + TLS 终结 + 反向代理真实 Apple WLOC,
  改写响应坐标实现 iOS 网络定位(WiFi/基站)虚拟定位。
  纯 Go 标准库实现, 无运行时依赖 (CGO 关闭, 交叉编译即用)。
  依赖本机 Go 工具链在 SDK 中编译; iPhone 需安装并完全信任路由器 CA。
endef

define Build/Prepare
	mkdir -p $(PKG_BUILD_DIR)
	cp -fpR ./src/* $(PKG_BUILD_DIR)/
endef

define Build/Compile
	cd $(PKG_BUILD_DIR) && \
		GOOS=$(GO_OS) GOARCH=$(GO_ARCH) GOARM=$(GO_ARM) GO_MIPS=$(GO_MIPS) \
		CGO_ENABLED=0 GOFLAGS=-mod=mod \
		go build -trimpath -ldflags "-s -w" -o wlocop .
endef

define Package/wlocop/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/wlocop $(1)/usr/bin/wlocop
	# 重新生成描述文件 / 重新签发 CA 的辅助脚本 (LuCI 界面通过 rpcd file.exec 调用)
	$(INSTALL_BIN) ./files/usr/bin/wlocop-reissue $(1)/usr/bin/wlocop-reissue
	# 网络环境自发现 CLI + 共享函数库 (init.d / uci-defaults / reissue 都会 source)
	$(INSTALL_BIN) ./files/usr/bin/wlocop-env $(1)/usr/bin/wlocop-env
	$(INSTALL_DIR) $(1)/usr/lib/wlocop
	$(INSTALL_CONF) ./files/usr/lib/wlocop/env.sh $(1)/usr/lib/wlocop/env.sh

	$(INSTALL_DIR) $(1)/etc/wlocop
	$(INSTALL_DIR) $(1)/etc/config
	$(INSTALL_CONF) ./files/etc/config/wlocop $(1)/etc/config/wlocop

	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) ./files/etc/init.d/wlocop $(1)/etc/init.d/wlocop

	$(INSTALL_DIR) $(1)/etc/uci-defaults
	$(INSTALL_BIN) ./files/etc/uci-defaults/40_wlocop $(1)/etc/uci-defaults/40_wlocop

	# strongSwan IKEv2 服务端配置: iPhone 必须连上原生 VPN, locationd 才会信任
	# 自签 CA (详见 DEPLOY.md §九)。
	# 1.1.03 起装到 conf.d/ 片段, 绝不覆盖 /etc/swanctl/swanctl.conf ——
	# 那个文件属于 strongswan-swanctl 包, 直接打包会导致 apk
	# "trying to overwrite ... owned by ..." 而安装失败。官方主 conf 末尾
	# 本就有 `include conf.d/*.conf`, 片段会自动加载 (详见 DEPLOY.md §九)。
	$(INSTALL_DIR) $(1)/etc/swanctl/conf.d
	$(INSTALL_CONF) ./files/etc/swanctl/conf.d/wlocop.conf $(1)/etc/swanctl/conf.d/wlocop.conf
endef

$(eval $(call BuildPackage,wlocop))
