# 通过隧道远程控制节点

把一台内网机器的 SSH 暴露成资源，从任何能连上中继的节点控制它。

```
控制端 ──▶ 中继节点 ◀── 目标节点（内网）
```

数据在控制端与目标节点之间端到端加密，中继只转发密文。

## 目标节点（内网机器）

```bash
# 1. 放二进制
scp raa-linux-amd64 target:/usr/local/bin/raa

# 2. 初始化
ssh target 'raa --data-dir /var/lib/raa init'

# 3. 加入中继节点所在的集群
#    在中继节点上先生成邀请码（见下一节），然后：
ssh target 'raa --data-dir /var/lib/raa pair --code <邀请码>'

# 4. 启动：共享 SSH，并向中继预建链路
ssh target 'raa --data-dir /var/lib/raa serve \
    --listen 0.0.0.0:7420 \
    --console 127.0.0.1:7421 \
    --forward 127.0.0.1:22 --forward-id ssh \
    --relay <中继的公网地址>:3000'
```

要点：

- `--forward` 的目标由**本机**决定，对端不能指定，否则这个资源会变成端口扫描器。
- `--relay` 必须写目标机能访问到的中继地址。
- 目标机不需要任何端口映射。

## 中继节点

```bash
# 常驻服务（配对不再需要停服）
raa --data-dir /var/lib/raa serve --listen 0.0.0.0:3000 \
    --console 127.0.0.1:3001 --advertise <公网IP>:3000
```

**加设备不再需要重启服务**：

```bash
# 运行中生成邀请（走控制台 API）
raa --data-dir /var/lib/raa invite --kind cluster --ttl 24h

# 对端执行 pair 后会显示一个确认码，在这里输入它
raa --data-dir /var/lib/raa pairing list
raa --data-dir /var/lib/raa pairing confirm <待确认 id> --code 6WC-AP9
```

方向是相反的：**加入方输入邀请码，宿主方输入确认码**。两个码都不上线：
邀请码经带外传递，确认码由两端各自从握手记录推导，只在屏幕上出现。

中继节点需要**公网可达**（或双方都能访问）。目标机与中继之间是普通出向连接，所以双重 NAT 也没问题。

## 控制端

```bash
# 起一个本地端口，转发到目标机的 ssh 资源
raa --data-dir ~/.local/share/raa forward \
    --peer <目标节点 node_id> \
    --via <中继地址> \
    --local 127.0.0.1:2222 \
    --resource ssh

# 另开终端
ssh -p 2222 <目标机用户名>@127.0.0.1
```

## 并发连接

`forward` 为每个对端缓存**一条**链路，每条本地连接在其上开一条新流：

```
ssh 连接 1 ─┐
ssh 连接 2 ─┼─▶ 同一条中继链路 ─▶ 目标
ssh 连接 3 ─┘
```

内层 QUIC 本身是多路复用的，所以不需要为每条 TCP 连接重建链路。链路断开时，下一条连接会自动重连一次。

**代价**：链路中途断开会让在途连接一起失败。这是复用的固有代价，换来的是握手次数从"每连接一次"降到"每断线一次"。

## 前提与限制

| 项 | 说明 |
| --- | --- |
| 信任 | 控制端与目标机必须同一集群；否则需要在目标机上 `grant --peer <控制端> --resource ssh` |
| 网络 | 控制端要能访问中继（公网地址，或同一局域网） |
| 中继选择 | 控制端如果在内网，用中继的**局域网地址**，公网地址会因 NAT 回环失败 |
| 端口 | 中继的 console 端口不能和 `--listen` 相同，因为服务端同时监听同号的 UDP 与 TCP |
| SSH 之外 | `--forward` 可以指向任意 TCP 服务，例如 172.17.0.1:8080 上的 Web 服务 |

## 为什么不是内嵌终端

隧道方案复用系统自带的 `ssh` 客户端：认证、密钥、`~/.ssh/config`、`scp`、端口转发全都不用重新实现。内嵌 Web 终端要自己做 PTY 和终端渲染，收益只在"浏览器里可用"，那是后续版本的事。
