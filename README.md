# CPS — Claude Personal Share

**为 CLIProxyAPI / VibeProxy 提供 Claude OAuth 周用量估算、账户限额与自动切换。**

**简体中文** · [English](README_EN.md)

[![Validate](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml/badge.svg)](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.26.10%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

CPS 复用代理中已有的 Claude OAuth 凭证，为每个账户维护本地周账本。累计估算用量达到上限后，插件切换到下一个可用账户；确认官方周重置后，再恢复该账户的可用份额。中文管理页面内嵌于 CPAMC，无需单独部署前端。

> [!IMPORTANT]
> 默认上限为官方周额度的 **10 个百分点**，可全局修改或为账户单独设置。用量来自官方周使用率的增量估算；他人并发、统计延迟和读数精度都会影响结果，单次请求也可能越过上限。**这不是精确的独立用量归因，也不保证实际消耗始终低于设定上限。**

## 功能

- **账户周上限**：默认 10 个百分点，可全局修改或按账户单独设置。
- **自动切换与恢复**：账户达到上限后换下一个，确认官方周重置后恢复。
- **当前账户与手动切换**：管理页高亮正在使用的账户，可手动指定或恢复自动顺序。
- **中文管理页**：内嵌于 CPAMC，复用控制台登录。

## 界面示例

![CPS 管理页面示例：默认周上限、当前使用的账户与各账户本周用量](docs/assets/dashboard.png)

示例数据：账户 A 已达到上限，B 正在使用并有请求在处理，C 单独设置了 15% 上限，可点「切换到此账户」手动切换。

## 快速开始

需要 Apple Silicon 上的 VibeProxy（或 CLIProxyAPI 8.1.7 / Linux），已有 Claude OAuth 凭证；构建需要 Go 1.26.10+、C 编译器和 make。

```bash
git clone https://github.com/ZijiYu/CPS.git && cd CPS
make build
./dist/cps-install --enable
```

安装器会备份原配置和插件。VibeProxy 未自动加载时，退出并重新打开。然后在控制台勾选「记住密码」登录，从菜单打开「Claude 周份额」。

独立 CLIProxyAPI、手动安装和 Linux 路径见 [使用指南](docs/GUIDE.md#安装)。

## 工作方式

插件在每个请求前后读取账户的官方周使用率，把差值记入本地账本；累计达到上限就停止选用该账户。读数受限流时先按 Token 暂估，下次读数再校正。详见 [计量方式与边界](docs/GUIDE.md#计量方式与边界)。

## 文档

- [使用指南](docs/GUIDE.md)：安装、管理页面、计量、配置、数据与备份、开发验证
- [管理 API](docs/API.md) · [架构与状态机](docs/ARCHITECTURE.md) · [官方额度的数据边界](docs/CLAUDE-QUOTA.md) · [旧金额计量](docs/LEGACY-API-BUDGET.md)
- [问题反馈](https://github.com/ZijiYu/CPS/issues)

MIT License，见 [LICENSE](LICENSE)、[NOTICE](NOTICE) 与 [第三方许可](THIRD_PARTY_LICENSES.txt)。本项目是独立插件，与 Anthropic 或 VibeProxy 维护者无隶属关系。
