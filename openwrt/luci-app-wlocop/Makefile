include $(TOPDIR)/rules.mk

PKG_NAME:=luci-app-wlocop
PKG_VERSION:=1.1.01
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
  Apple WLOC 网络定位改写服务的 LuCI 配置界面 (在路由器 Web 上设置目标经纬度)。
  服务配置走 UCI, 虚拟定位坐标走 wlocop CLI 读写 settings.json。
endef

define Build/Compile
endef

define Package/luci-app-wlocop/install
	$(CP) ./root/* $(1)/
	$(INSTALL_DIR) $(1)/www/luci-static/resources/view
	$(INSTALL_DATA) ./htdocs/luci-static/resources/view/wlocop.js $(1)/www/luci-static/resources/view/wlocop.js
endef

$(eval $(call BuildPackage,luci-app-wlocop))
