# NapCat (headless QQNT) image with the qq-miniapp-openauth plugin baked in.
# 原 mlikiowa/napcat-docker 已于 2026-11-16 从 Docker Hub 下架；使用逐层哈希一致的社区备份镜像，
# 可用 NAPCAT_IMAGE 切换为其它镜像源（见 .env.example）。
ARG NAPCAT_IMAGE=superen7527/napcat-docker:v4.18.42
FROM ${NAPCAT_IMAGE}

COPY plugins/qq-miniapp-openauth /opt/qq-farm-bot/qq-miniapp-openauth
COPY entrypoint.sh /usr/local/bin/qq-farm-napcat-entrypoint

RUN chmod +x /usr/local/bin/qq-farm-napcat-entrypoint

ENTRYPOINT ["/usr/local/bin/qq-farm-napcat-entrypoint"]
