# OpenWrt VM 测试手册

## 目标

这份手册描述当前已落地的两层测试体系、运行方式，以及未来接入 CI 的建议路线。

当前唯一真值环境是 **Mac + QEMU + OpenWrt ARM VM**。UTM 只用于人工调试，不作为验收结果来源。若要上 CI，需要 **自托管 Apple Silicon runner**，不能假设云 CI 自带可用执行环境。

## 关于 API 契约测试的说明

早期版本中存在独立的 VM-backed API 契约测试脚本（`test-api-contract.sh`）和浏览器驱动的 E2E 测试（Playwright）。它们已被移除，原因如下：

- **API 契约覆盖**：`server/*_test.go` 中的 Go 单元测试通过 `MemoryNft` + `MemoryFileStore` mock 对所有 API 端点进行契约验证，覆盖 happy path、负例矩阵、幂等性、错误 fixture 等场景，维护成本远低于需要真实 VM 的 shell 脚本，且在任何环境下都可运行。
- **浏览器 E2E 覆盖**：portal 是一个结构简单的管理仪表板，Go API 测试加上前端组件测试已提供足够覆盖，不需要完整的 Playwright E2E 层。

## 运行前提

执行任一 VM-backed 测试前，需要满足以下前提：

1. 宿主机是 macOS，且可运行 QEMU。
2. 已具备 OpenWrt ARM VM 所需依赖与本地权限。
3. 仓库中的 OpenWrt VM 脚本可正常执行，尤其是 `scripts/openwrt-vm/test-common.sh --ensure-vm-ready`。
4. `/api/refresh-route` 必须走 fixture seam，不能把公网 APNIC 当成测试依赖。

首次运行前先构建带 `kmod-nft-tproxy` 的镜像（官方镜像没有这个模块，代理规则装不上），再用它启动 VM：

```sh
bash scripts/openwrt-vm/build-imagebuilder-image.sh
OPENWRT_IMAGE=.tmp/openwrt-vm/out/openwrt-vm-ci.img bash scripts/openwrt-vm/boot-vm.sh
```

`OPENWRT_IMAGE` 只对直接执行的 `boot-vm.sh` 有效。后面的测试脚本会沿用正在运行的 VM。

其中，`bash scripts/openwrt-vm/test-common.sh --ensure-vm-ready` 是当前 VM readiness 与 deploy 真值入口。它会串行完成 boot、wait-ready、单二进制 deploy、首启自举，以及 canonical service wiring 断言。

## 两层测试边界

当前测试体系分两层，边界固定，不要混用。

### 第 1 层，快速层（后端 Go 测试 + 前端组件测试）

这层不依赖真实 VM，目标是快速验证后端 API 处理逻辑、前端 Preact 组件、状态流转、反馈文案和交互禁用语义。

后端 Go 测试覆盖所有 API 端点的契约、nftables 操作、健康检查生命周期等，使用 mock 实现，在本地和 CI 上均可稳定运行。

入口命令：

```sh
# 后端快速层
cd server && go test ./...

# 前端快速层
cd portal && npm run test:component
```

适用场景：

- PR 快速阻塞
- 后端 API 处理逻辑与端点契约回归
- 前端状态机与组件反馈回归
- 在 VM 还没启动前先发现明显后端/前端逻辑问题

### 第 2 层，VM 平台集成测试

这层通过真实 OpenWrt VM 验证平台级行为，包括热插拔、`opkg` 安装以及 LuCI 入口探针。它不依赖浏览器，专注于 guest 副作用与平台集成正确性。

入口命令：

```sh
bash scripts/openwrt-vm/test-common.sh --ensure-vm-ready
bash scripts/openwrt-vm/test-hotplug.sh
bash scripts/openwrt-vm/test-ipk-install.sh --service-only
bash scripts/openwrt-vm/test-luci-proxy-probe.sh
```

适用场景：

- 热插拔、代理开关与策略路由验证
- IPK 打包与 opkg 安装流程验证
- LuCI/uhttpd 同源承载可行性探针

## VM readiness 与 deploy 真值

当前 VM 环路的真值不是预置 tar 包、预置目录树，也不是手工把 config/init/files 整包拷进 guest。唯一真值是：

```sh
bash scripts/openwrt-vm/test-common.sh --ensure-vm-ready
```

该入口当前会执行以下步骤：

1. 若 VM 未运行，则先执行 `boot-vm.sh`。
2. 执行 `wait-ready.sh`，确认 SSH/ubus 可用。
3. 调用 `scripts/openwrt-vm/deploy.sh`，把 host 侧刚编译的单个 `linux/arm64` 二进制上传到 guest 临时目录。
4. deploy 只把这个单二进制安装到 `/etc/transparent-proxy/server`，不会额外上传 tar.gz、配置目录树或托管文件目录。
5. deploy 直接触发首启自举，由 `/etc/transparent-proxy/server -c /etc/transparent-proxy/config.yaml` 负责生成 canonical `config.yaml`、`/etc/init.d/transparent-proxy` 与所需托管资产。
6. `test-common.sh` 最后断言 canonical layout 和 service wiring 已成立，其中 init 脚本必须包含 `/etc/transparent-proxy/server -c /etc/transparent-proxy/config.yaml`。

因此，后续平台集成测试链路看到的 guest 状态，都是"复制单个二进制并触发首启自举"后的结果，而不是历史上的预装资产模型。

## LuCI/uhttpd 同源承载可行性探针

在推进 LuCI 入口方案前，先运行专用探针判断"是否能在当前 VM 镜像上通过 LuCI/uhttpd 暴露受保护同源子路径给 `transparent-proxy`"。

入口命令：

```sh
bash scripts/openwrt-vm/test-luci-proxy-probe.sh
bash scripts/openwrt-vm/test-luci-proxy-probe.sh --force-negative
```

行为约定：

- 脚本会先调用 `bash scripts/openwrt-vm/test-common.sh --ensure-vm-ready` 作为 readiness 真值入口。
- 输出二值结果：`SAME_ORIGIN_SUPPORTED=1` 或 `SAME_ORIGIN_SUPPORTED=0`。
- **当前状态**：在当前 OpenWrt VM 镜像上，探针结果已锁定为 `SAME_ORIGIN_SUPPORTED=0`。这意味着 LuCI 插件目前仅支持 **fallback-only** 模式，即 LuCI 界面仅作为跳转到独立管理页面的入口。
- 退出码契约：`0=支持`，`20=不支持（探针已完成并写出证据）`，`1=脚本执行失败`。
- 机器可读结果写入：`.tmp/openwrt-vm/luci-probe.env`。
- 证据写入：
  - `.tmp/openwrt-vm/luci-probe-summary.txt`
  - `.sisyphus/evidence/task-1-luci-proxy-probe.txt`
  - 负路径时额外写 `.sisyphus/evidence/task-1-luci-proxy-probe-error.txt`
- `--force-negative` 用于强制演练失败分支，并显式打出 Task 9 fallback marker。

## ipk 安装回归

```sh
bash scripts/openwrt-vm/test-ipk-install.sh --service-only
```

- 先调用 `bash scripts/openwrt-vm/test-common.sh --ensure-vm-ready`。
- 本地构建 `transparent-proxy` ipk，在 VM 上执行 `opkg install`。
- 验证 canonical service 资产、服务已启用并在运行、没有装上 LuCI 文件，以及 `/api/status` 返回 200。
- 证据写入 `.sisyphus/evidence/task-10-service-only.txt`。

升级和卸载没有 VM 测试。

## fixture seam，与公网解耦

`/api/refresh-route` 的测试必须显式依赖 fixture seam，而不是公网。

关键环境变量：

- `TP_REFRESH_ROUTE_FIXTURE`
- `TP_CHNROUTE_FIXTURE_PATH`

当前约定：

1. `TP_REFRESH_ROUTE_FIXTURE` 提供默认 fixture 路径。
2. wrapper 和测试套件会把该 seam 显式注入到 guest 进程。
3. `refresh-route` 测试不依赖公网，不应把 `ftp.apnic.net` 可用性当成阻塞条件。

也就是说，只要 fixture 正常，`/api/refresh-route` 的成功路径和失败路径都可以在离线或受限网络下稳定复现。

## 统一契约变量

以下变量是本手册里最重要的运行契约：

- `TP_API_BASE_URL`：VM API 基础地址，默认 `http://127.0.0.1:1444`。
- `TP_REFRESH_ROUTE_FIXTURE`：`refresh-route` 默认 fixture 文件。
- `TP_CHNROUTE_FIXTURE_PATH`：chnroute fixture 文件路径。

## 单入口

```sh
bash scripts/openwrt-vm/test-all.sh
```

依次执行 Go 测试 -> hotplug -> IPK install -> LuCI probe，任一步失败即退出。它不跑前端组件测试，需要另外执行 `cd portal && npm run test:component`。LuCI 探针退出码 20（不支持）按通过处理。

## artifacts 位置

### VM artifacts

VM 相关日志和失败留痕默认位于：

```sh
.tmp/openwrt-vm/artifacts/
.tmp/openwrt-vm/logs/
.tmp/openwrt-vm/run/
```

其中：

- `collect-artifacts.sh` 会在 wrapper 或 suite 失败时尽力补采 guest 证据
- QEMU、deploy、wait-ready 等辅助信息也会落在 `.tmp/openwrt-vm/` 下
- 若失败发生在 readiness/deploy 阶段，优先把 `test-common.sh --ensure-vm-ready` 视为真值入口回放问题

## 推荐执行顺序

### 本地开发

先跑快速层：

```sh
cd server && go test ./...
cd portal && npm run test:component
```

需要完整真值验证时再跑：

```sh
bash scripts/openwrt-vm/test-all.sh
```

## 失败排查顺序

排查时按下面顺序走，最快也最省时间：

1. **快速层**：先确认 `cd server && go test ./...` 和 `cd portal && npm run test:component` 是否通过。Go 测试失败通常意味着 API 端点契约、nftables 逻辑或健康检查行为有问题；前端测试失败意味着组件状态、渲染或交互语义有问题。
2. **VM readiness / deploy 层**：再看 `bash scripts/openwrt-vm/test-common.sh --ensure-vm-ready`，先确认单二进制上传、首启自举、canonical wiring 是否成立。
3. **平台集成层**：然后看 `test-hotplug.sh`、`test-ipk-install.sh` 等。如果这里已经失败，排查 IPK 打包、opkg 生命周期和 guest 副作用。
4. **VM artifacts**：最后看 `.tmp/openwrt-vm/artifacts/`、`.tmp/openwrt-vm/logs/`、guest 侧收集结果，确认是不是 VM 未就绪、单文件 deploy 未完成、首启自举失败或 OpenWrt 侧命令失败。

一句话版顺序：**Go/组件 -> ensure-vm-ready -> 平台集成 -> VM artifacts**。

## CI 路线建议

当前只写路线建议，不直接启用新的 CI pipeline。

建议分层如下：

1. **Tier 1，轻量阻塞**
   - 先在普通环境跑 `cd server && go test ./...` 和 `cd portal && npm run test:component`
   - 这层不要求 VM，涵盖所有 API 契约验证
2. **Tier 2，VM-backed**
   - 在自托管 Apple Silicon runner 上跑 `bash scripts/openwrt-vm/test-all.sh`
   - 其真值前提仍是 `scripts/openwrt-vm/test-common.sh --ensure-vm-ready` 所代表的单文件安装契约

不建议：

- 假设 GitHub-hosted 或其他云 runner 默认带有可用 Apple Silicon + QEMU + OpenWrt VM 能力

## 常用命令速查

```sh
# 快速层（后端 + 前端，含所有 API 契约验证）
cd server && go test ./...
cd portal && npm run test:component

# VM readiness / 单文件 deploy 真值入口
bash scripts/openwrt-vm/test-common.sh --ensure-vm-ready

# LuCI/uhttpd 同源承载可行性探针
bash scripts/openwrt-vm/test-luci-proxy-probe.sh
bash scripts/openwrt-vm/test-luci-proxy-probe.sh --force-negative

# IPK 安装回归
bash scripts/openwrt-vm/test-ipk-install.sh --service-only

# 单入口
bash scripts/openwrt-vm/test-all.sh
```
