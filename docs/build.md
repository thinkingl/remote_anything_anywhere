# 从源码构建

## 前置条件

| 依赖 | 版本 | 说明 |
| --- | --- | --- |
| Go | **1.26+** | 由 `quic-go v0.66` 与 `modernc.org/sqlite` 要求；无 CGO 依赖 |
| Node.js | 20+ | **仅**在需要重新构建控制台前端时需要；`web/dist` 已提交 |

不需要 `protoc`——生成的 protobuf 代码已提交，只有修改 `.proto` 时才需要。

## 构建

```bash
git clone https://github.com/thinkingl/remote_anything_anywhere
cd remote_anything_anywhere

# 本机
./scripts/build.sh

# 交叉编译
GOOS=linux GOARCH=amd64 ./scripts/build.sh raa-linux-amd64
GOOS=linux GOARCH=arm64 ./scripts/build.sh raa-linux-arm64
GOOS=linux GOARCH=arm   GOARM=7 ./scripts/build.sh raa-linux-armv7
```

`make build` 等价于 `./scripts/build.sh bin/raa`。

### 版本号

构建脚本把版本注入二进制，格式是：

```
<分支名>_<最后提交时间>_<commit 短哈希>
main_20261213-0047_eea0f683
```

- 分支名里的 `/` 换成 `-`
- 提交时间取 `git log -1` 的提交时间，格式 `YYYYMMDD-HHMM`
- 哈希取 8 位，够任何 git 命令解析，又不至于难读
- 工作区有未提交改动时追加 `-dirty`——版本与源码对不上，比没有版本更糟

脚本是唯一的版本来源，所以在部署机上直接跑 `./scripts/build.sh` 和在开发机上 `make build` 得到的戳一致。需要手工指定时用 `VERSION=...`。

## 网络受限时

国内环境常常拉不动 `proxy.golang.org`：

```bash
export GOPROXY=https://goproxy.cn,direct
# 或
export GOPROXY=https://mirrors.aliyun.com/goproxy/,direct
```

`modernc.org/sqlite` 依赖较多，首次下载可能需要几分钟。

## 验证

```bash
make check      # go vet + go test + 前端组件测试
make build      # 先跑 check，再构建
```

`make build` 依赖 `check`：**构建不会产出一个连自己测试都过不了的二进制**。前端测试在 `web/node_modules` 缺失时会明确提示跳过——静默通过比跳过更糟。

```bash
go test ./...          # 仅后端
cd web && npm test     # 仅前端（vitest + jsdom）
```

测试不依赖外部网络，也不需要真实设备：QUIC、TCP、配对、中继、隧道都在本机回环上验证。

## 重新生成前端

```bash
cd web
npm install --no-audit --no-fund
npm run build        # 输出到 web/dist，被 go:embed 打进二进制
```

前端构建产物已提交，所以只在改动前端时才需要这一步；这样 CI 与部署机都不需要 Node。

## 重新生成 protobuf

```bash
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
make proto           # 需要 protoc
```
