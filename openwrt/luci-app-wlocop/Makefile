include $(TOPDIR)/rules.mk

PKG_NAME:=luci-app-wlocop
PKG_VERSION:=2.0.0
PKG_RELEASE:=1
PKG_LICENSE:=MIT
PKG_MAINTAINER:=563617356
PKGARCH:=all

include $(INCLUDE_DIR)/package.mk

define Package/luci-app-wlocop
  SECTION:=luci
  CATEGORY:=LuCI
  SUBMENU:=3. Applications
  TITLE:=WLOC 虚拟定位 (Apple WLOC 网络定位改写)
  DEPENDS:=+wlocop +rpcd +uhttpd
  PKGARCH:=all
endef

define Package/luci-app-wlocop/description
  Apple WLOC 网络定位改写服务 (2.0, 免 CA/免 VPN) 的 LuCI 配置界面。
  服务配置走 UCI (监听/代理/上游 DNS/管理端口); 虚拟定位坐标/精度/海拔/扰动半径/GPX 轨迹
  经 wlocop CLI 与设置 API 读写 settings.json / route.json, 并展示运行状态。
endef

define Build/Compile
endef

define Package/luci-app-wlocop/install
	$(CP) ./root/* $(1)/
	$(INSTALL_DIR) $(1)/www/luci-static/resources/view
	$(INSTALL_DATA) ./htdocs/luci-static/resources/view/wlocop.js $(1)/www/luci-static/resources/view/wlocop.js
endef

$(eval $(call BuildPackage,luci-app-wlocop))
