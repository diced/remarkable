FROM debian:bookworm-slim
ARG TABLET_ARCH=armhf
ARG QT_TRIPLET=arm-linux-gnueabihf
ENV QT_TRIPLET=$QT_TRIPLET
RUN set -eu; \
    if [ "$(dpkg --print-architecture)" = "$TABLET_ARCH" ]; then compiler=g++; \
    else dpkg --add-architecture "$TABLET_ARCH"; compiler="g++-$QT_TRIPLET"; fi; \
    apt-get update; \
    apt-get install -y --no-install-recommends "$compiler" qt6-base-dev-tools ca-certificates; \
    mkdir -p /opt/qt /tmp/qt-packages; cd /tmp/qt-packages; \
    apt-get download qt6-base-dev:"$TABLET_ARCH" qt6-declarative-dev:"$TABLET_ARCH" libqt6core6:"$TABLET_ARCH" libqt6gui6:"$TABLET_ARCH" libqt6network6:"$TABLET_ARCH" libqt6qml6:"$TABLET_ARCH"; \
    for package in *.deb; do dpkg-deb -x "$package" /opt/qt; done; \
    rm -rf /tmp/qt-packages /var/lib/apt/lists/*
WORKDIR /src
