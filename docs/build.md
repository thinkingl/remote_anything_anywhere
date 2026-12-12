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
go build -trimpath -ldflags '-s -w' -o raa ./cmd/raa

# 交叉编译
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o raa-linux-amd64 ./cmd/raa
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '-s -w' -o raa-linux-arm64 ./cmd/raa
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags '-s -w' -o raa-linux-armv7 ./cmd/raa
```

或直接 `make build`。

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
go test ./...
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
