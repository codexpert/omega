# Throwaway server for vps_test.go. Runs plain sshd by default; pass
# /sbin/init to get a systemd host.
FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends openssh-server sudo procps systemd systemd-sysv dbus \
 && rm -rf /var/lib/apt/lists/*
RUN for u in deploy plain asker; do useradd -m -s /bin/sh $u && echo "$u:throwaway-$u" | chpasswd; done \
 && echo 'deploy ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/deploy \
 && echo 'asker ALL=(ALL) ALL' > /etc/sudoers.d/asker \
 && ssh-keygen -A && systemctl enable ssh \
 && echo "PerSourcePenalties no" > /etc/ssh/sshd_config.d/test.conf
COPY docker-stub /usr/local/bin/docker
COPY units/ /etc/systemd/system/
RUN chmod 755 /usr/local/bin/docker
CMD ["sh", "-c", "mkdir -p /run/sshd && exec /usr/sbin/sshd -D -e"]
