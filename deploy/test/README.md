# 测试服务器镜像

在测试服务器的 new-api 仓库中执行 `deploy/test/build-image.sh`。它从当前 Git 提交构建 `new-api-test:<提交前 9 位>`，不会切换运行中的服务。部署时保留原有的备份、健康检查和回滚流程。旧版 `releases/*/deploy.py` 会把上一版应用当作基础镜像，请勿复用其中生成 Dockerfile 和执行 docker build 的代码。

源码构建复用测试机的 Node、`web/node_modules`、Go 工具链和模块缓存。依赖变更时先按锁文件更新缓存。源码快照和二进制文件都在临时目录中，退出时删除。若已有编译产物，传入提交和二进制路径即可单独打包。脚本在容器内核对版本号后才会打标签。

```bash
# 从当前提交构建
deploy/test/build-image.sh

# 只验证已有产物的打包结果，保留现有标签。去掉 --check 即可打标签。
deploy/test/build-image.sh --check 6758d1bce /opt/new-api-test/releases/6758d1bce/new-api
```

## 运行镜像

首次配置时执行一次 `deploy/test/build-image.sh --init-runtime`。它从根 Dockerfile 的 `runtime` 阶段构建 `new-api-test-runtime:bookworm-v1`，将镜像 ID 记录在 `/opt/new-api-test/bookworm-v1.iid`。日常打包只使用与记录一致的本地镜像，构建上下文仅包含二进制和许可证文件。

清理 Docker 缓存时保留该镜像和 ID 文件。若镜像丢失，从备份恢复相同 ID 的镜像。要更新系统依赖，先更换脚本中的运行镜像版本，再初始化新版本并用 `--check` 验证。每个运行镜像版本有独立的 ID 文件。
