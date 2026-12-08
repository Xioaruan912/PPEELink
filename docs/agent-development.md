# 面板与 Agent 独立开发

Agent 的源码、Go module、测试、构建与 CI 位于同一仓库的 `agent` 分支。
该分支不包含面板 API、数据库或前端，独立产物约14MiB。
面板源码仅保留管理接口、协议数据类型与本机代理/路由追踪运行库，不包含远端工作程序入口、tmux运行管理或测速工具安装执行代码。

## Agent 发布

1. 在 `agent` 分支修改代码，按 `agentversion/version.go` 递增发行编号；运行分支 README 中的测试。
2. 执行 Agent 分支的 `./build.sh`，得到三种架构程序和 `dist/release.json`。
3. 将同批产物上传到面板工作目录 `downloads/agent/`。先上传程序，最后原子切换发行清单；也可通过 `PPEELINK_AGENT_RELEASE_DIR` 指向独立发行目录。
4. 在面板请求更新。面板按服务器架构下发独立 Agent；下载和回报使用发行清单 SHA256，与面板本身的文件和构建版本无关。

修改协议字段时需保持两端兼容，并运行跨进程兼容测试。旧的 `agent`、`monitor`、`probe` 子命令和下载 URL 保持兼容。面板未配置发行产物时会明确返回503，不会把面板程序作为后备 Agent。

首次分离使用同一个功能发行编号1.17，接口和任务行为保持一致；文件 SHA256 因去除面板代码而变化。
升级过程中 tmux 独立会话服务不会被替换或结束。

## 面板构建

面板 `build.sh` 只构建前端和面板程序。Agent 独立构建，不需要同步修改或重编译面板。
Docker发布 CI 单独 checkout `agent` 分支，构建 Agent 后把产物复制至 `agent-artifacts/` 作为镜像输入；源码不进入面板构建上下文。手动构建包含 Agent 下载的镜像前，同样需要将 `dist/` 复制到该目录。
镜像默认使用所包含的 Agent 产物；需要独立热发布时，可以显式挂载发行目录。

## 跨进程兼容测试

在 Agent 分支编译测试辅助程序：

```sh
go test -c -o /tmp/ppeelink-agent-integration.test .
```

在面板分支运行：

```sh
PPEELINK_AGENT_TEST_BINARY=/tmp/ppeelink-agent-integration.test go test ./integration
```

此测试以独立子进程运行 Agent 的终端传输代码，验证所有者隔离、会话操作、一次性票据和重连。
需要 root、systemd、tmux，并使用独立测试服务和临时目录，不操作用户现有会话。

## 首次安装的发行信任

新安装脚本只通过 HTTPS 生成，并要求面板从发行目录之外读取受信 Ed25519 公钥。已有 Agent 的拉取协议不变。启用公钥后，面板为升级/下载读取的 manifest 也必须带有效签名。

1. 在可信、隔离的发行环境使用已有 Ed25519 私钥对构建产生的 **原样** `release.json` 生成分离签名：
   `openssl pkeyutl -sign -rawin -inkey /secure/release-private.pem -in dist/release.json -out dist/release.json.sig`。
2. 面板配置 `PPEELINK_AGENT_PUBLIC_KEY_FILE`，指向通过可信途径交付的 PEM 公钥。容器只读挂载公钥；不要把私钥放进面板、镜像、发行目录或仓库。一个环境缺公钥时不会生成 Linux 首装脚本。
3. 将该发行的二进制、manifest 和签名作为同一代，切换完整目录或指向它的配置。不要就地改写正在服务的二进制。签名与 manifest 不匹配时安全失败；可以切回上一次已签名的整套发行。安装脚本从受信面板取得签名所绑定的架构摘要，再经 HTTPS 下载并验 SHA-256，失败不替换原程序。面板 TLS、本机部署环境和公钥配置仍属于信任边界。

项目的 Compose 示例仅监听宿主回环，数据库、模板和日志各自持久化，不挂载覆盖镜像程序目录。对外访问前通过 HTTPS 反向代理配置面板，首次登录密码只从服务器私有终端读取（详见首次启动说明）。

## 升级顺序与验收

- 先升级面板，再升级 Server Agent，见 [账户流量批次](agent-account-traffic.md)。配置回退应保留 Agent 工作目录；存在未确认流量时不要降级 Agent。
- 面板升级会要求重新登录；现有管理员及订阅绑定保持，自动化令牌需按新路由权限复验。新安装默认监听回环。用户 Agent 升级回执不跨面板重启保存，且同版本重装不能仅凭版本号确认。
- 启用了旧云备份的实例，请先保管已有快照，再独立配置并验证 [备份密钥](webdav-encrypted-backup.md)。不得把 WebDAV 密码、备份密钥或签名私钥提交到仓库。
