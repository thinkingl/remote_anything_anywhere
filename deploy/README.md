# 部署示例

这套拓扑在真实环境里跑过：一个公网可达的中继节点，两个位于 NAT 后的实例，一台 armv7 设备，以及一台只跑客户端命令的开发机。

## 拓扑

```
                    公网入口 180.154.116.163:3000
                              │
                         ┌────▼────┐
                         │ 中继节点 │  公网可达，carries traffic for others
                         └────┬────┘
              ┌───────────────┼───────────────┐
         ┌────▼────┐     ┌────▼────┐     ┌────▼────┐
         │ 实例 1  │     │ 实例 2  │     │  armv7  │   都在 NAT 后，
         └─────────┘     └─────────┘     └─────────┘   主动连中继
```

NAT 后的节点**主动保持到中继的连接**；QUIC 连接是双向的，中继可以在这些连接上开流，所以能反过来触达它们。

## 节点单元

`raa.service.template` 是单元模板，替换占位符后安装：

```bash
sed -e 's|@BIN@|/usr/local/bin/raa|' \
    -e 's|@DATA_DIR@|/var/lib/raa|' \
    -e 's|@LISTEN@|0.0.0.0:3000|' \
    -e 's|@CONSOLE@|127.0.0.1:3001|' \
    -e 's|@ADVERTISE@|lizhixing.top:3000|' \
    -e 's|@RELAY@|lizhixing.top:3000|' \
    -e 's|@UNIT@|raa.service|' \
    -e 's|@USER@|root|' \
    deploy/raa.service.template | sudo tee /etc/systemd/system/raa.service
sudo systemctl daemon-reload
sudo systemctl enable --now raa
```

要点：

- `--advertise` 必须写**别人能访问到的地址**，不能写 `0.0.0.0`。
- `--relay` 指向中继，它同时承担两件事：把流量转给 NAT 后的对端，以及作为本节点被中继反向触达的通道。
- `Restart=always` 是远程升级能自愈的前提（见单元模板里的注释）。

## 控制台访问

控制台只绑 loopback，这是刻意的。要让浏览器访问，用 `console-forward.sh`：

```bash
# 另一台机器上的控制台：SSH 隧道，断线自动重连
deploy/console-forward.sh ssh 192.168.1.10 13010 relay-host 127.0.0.1 3001

# 本机的控制台：socat（本机 SSH 到 localhost 未必可用）
deploy/console-forward.sh socat 192.168.1.10 13301 127.0.0.1 7431
```

一个节点一个转发。给常用的节点固定端口，其他的用空闲端口；端口号写进该节点的 `console_url`（`PUT /api/v1/console-urls`），列表里就有跳转链接。

## 集群

节点加入集群用邀请码配对，**不需要重启服务**：

```bash
# 中继上
raa invite --kind cluster --ttl 24h

# 新节点
raa pair --code '<邀请码>' --advertise <本机可达地址>

# 中继上确认（输入新节点显示的确认码）
raa pairing list
raa pairing confirm <id> --code <码>
```

## 升级

```bash
# 把各架构的二进制放到中继的 <data>/artifacts/raa-<goos>-<goarch>
raa upgrade --cluster \
    --artifact linux/amd64=/var/lib/raa/artifacts/raa-linux-amd64 \
    --artifact linux/arm=/var/lib/raa/artifacts/raa-linux-arm \
    --version 0.8.8
```

任务写进数据库后由守护进程执行；中继自己最后升级，重启后从库里恢复并收尾。控制台的 **Jobs** 页可以看到每一步的状态。
