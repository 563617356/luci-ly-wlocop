# wlocop 构建 / 部署辅助
#
# 用法（在仓库根目录执行）:
#   make build-arm64   交叉编译 OpenWrt aarch64 静态二进制 -> wlocop/wlocop_arm64
#   make test          跑单元测试（含 gzip + 嵌套 protobuf 改写）
#   make vet           go vet
#   make deploy        先 build-arm64, 再用 tools/deploy_patch.py 部署到路由器
#   make clean         删除本地构建产物（均已被 .gitignore 忽略, 不会入库）
#
# 说明: 二进制是纯 Go 标准库 + CGO_ENABLED=0, 故单文件静态链接, 无需路由器 libc。
#       交叉编译只需本机装 Go >= 1.22, 不需要任何第三方依赖或联网。

GO ?= go

.PHONY: build-arm64 test vet deploy clean

# 路由器用 aarch64 静态二进制
build-arm64:
	cd wlocop && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -o wlocop_arm64 .

# 单元测试（含 gzip / 嵌套 protobuf 改写）
test:
	cd wlocop && $(GO) test -count=1 ./...

vet:
	cd wlocop && $(GO) vet ./...

# 构建并部署到路由器（host/密码写在 tools/deploy_patch.py）
# 注: Windows 上若 python3 不在 PATH, 改用托管 venv 解释器:
#   ".../.workbuddy/binaries/python/envs/default/Scripts/python.exe" tools/deploy_patch.py
deploy: build-arm64
	python3 tools/deploy_patch.py

clean:
	rm -f wlocop/wlocop_arm64 wlocop/wlocop_arm
