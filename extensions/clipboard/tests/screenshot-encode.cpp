// Build with tablet/native/screenshot.cpp and Qt6Gui. If the rm-shot v1.2.0
// stb_image_write.h is on the include path, also time that encoder on the same page.
#include "screenshot.h"
#include <QCoreApplication>
#include <QElapsedTimer>
#include <QFile>
#include <QTemporaryDir>
#include <algorithm>
#include <array>
#include <cstdio>
#ifdef COMPARE_RM_SHOT
#define STB_IMAGE_WRITE_IMPLEMENTATION
#include "stb_image_write.h"
#endif

static QRgb expected(quint16 p) {
    return qRgb(((p >> 11) & 31) * 255 / 31, ((p >> 5) & 63) * 255 / 63, (p & 31) * 255 / 31);
}

static bool matches(const QImage &frame, const QString &path, bool indexed) {
    if (!Screenshot::writePng(frame, path)) return false;
    QFile file(path);
    char colorType;
    if (!file.open(QIODevice::ReadOnly) || !file.seek(25) || !file.getChar(&colorType)) return false;
    if (indexed ? (colorType != 0 && colorType != 3) : colorType != 2) return false;
    QImage decoded(path);
    if (decoded.size() != frame.size()) return false;
    for (int y = 0; y < frame.height(); ++y) {
        const auto *row = reinterpret_cast<const quint16 *>(frame.constScanLine(y));
        for (int x = 0; x < frame.width(); ++x) {
            const auto rgb = frame.format() == QImage::Format_RGB16 ? expected(row[x]) : frame.pixel(x, y) | 0xff000000;
            if (decoded.pixel(x, y) != rgb) return false;
        }
    }
    return true;
}

template<class Write> static double medianMs(Write write) {
    std::array<qint64, 7> samples;
    for (auto &ns : samples) {
        QElapsedTimer t;
        t.start();
        if (!write()) return -1;
        ns = t.nsecsElapsed();
    }
    std::sort(samples.begin(), samples.end());
    return double(samples[samples.size()/2]) / 1000000;
}

int main(int argc, char **argv) {
    QCoreApplication app(argc, argv);
    QTemporaryDir tmp;
    if (!tmp.isValid()) return 1;
    const auto path = tmp.filePath("test.png");
    for (int colors : {1, 2, 256, 257, 65536}) {
        QImage tile(263, 257, QImage::Format_RGB16);
        for (int y = 0; y < tile.height(); ++y) {
            auto *row = reinterpret_cast<quint16 *>(tile.scanLine(y));
            for (int x = 0; x < tile.width(); ++x)
                row[x] = quint16(((x + y*tile.width()) % colors) * 97);
        }
        QImage bgra(tile.size(), QImage::Format_RGB32);
        for (int y = 0; y < bgra.height(); ++y) {
            const auto *row = reinterpret_cast<const quint16 *>(tile.constScanLine(y));
            auto *out = reinterpret_cast<quint32 *>(bgra.scanLine(y));
            for (int x = 0; x < bgra.width(); ++x)
                out[x] = (quint32((x+y) % 256) << 24) | (expected(row[x]) & 0x00ffffff);
        }
        if (!matches(tile, path, colors <= 256) || !matches(bgra, path, colors <= 256)) {
            std::fprintf(stderr, "Framebuffer round trip failed with %d colors\n", colors);
            return 2;
        }
    }
    QImage rgb32(261, 47, QImage::Format_RGB32);
    for (int y = 0; y < rgb32.height(); ++y)
        for (int x = 0; x < rgb32.width(); ++x) rgb32.setPixel(x, y, qRgb(x % 256, y, (x*y) % 256));
    if (!matches(rgb32, path, false) || Screenshot::writePng({}, path) ||
        Screenshot::writePng(rgb32, tmp.filePath("missing/failed.png"))) return 3;

    QImage page(1404, 1872, QImage::Format_RGB16);
    quint32 seed = 42;
    page.fill(Qt::white);
    for (int y = 60; y < page.height() - 48; y += 34) {
        for (int x = 52; x < page.width() - 56; x += 15) {
            seed = seed * 1664525 + 1013904223;
            if (seed % 7 == 0) continue;
            for (int j = 0; j < 16; ++j) {
                auto *row = reinterpret_cast<quint16 *>(page.scanLine(y+j));
                for (int i = 0; i < 11; ++i)
                    if ((seed >> ((i+j)%24)) & 1) row[x+i] = j % 5 ? 0x1082 : 0x7bef;
            }
        }
    }
    // The installed 3.29.2.1 framebuffer is 32-bit BGRA. Match rm-shot's
    // RGB samples exactly and compare encoders on that native input.
    QImage bgra(page.size(), QImage::Format_RGB32);
    for (int y = 0; y < page.height(); ++y) {
        const auto *row = reinterpret_cast<const quint16 *>(page.constScanLine(y));
        auto *out = reinterpret_cast<quint32 *>(bgra.scanLine(y));
        for (int x = 0; x < page.width(); ++x) out[x] = expected(row[x]);
    }
    if (!matches(bgra, path, true)) return 4;
    const auto fast = medianMs([&] { return Screenshot::writePng(bgra, path); });
    if (fast < 0) return 5;
    std::printf("Generated 1404x1872 page, median of 7 writes. Clipboard %.1f ms, %lld bytes\n",
                fast, static_cast<long long>(QFile(path).size()));
    if (argc == 2 && !QFile::copy(path, QString::fromLocal8Bit(argv[1]))) return 7;
#ifdef COMPARE_RM_SHOT
    // Use exactly the same RGB samples as the production capture.
    const QImage reference = bgra.convertToFormat(QImage::Format_RGB888);
    const auto name = QFile::encodeName(path);
    const auto old = medianMs([&] { return stbi_write_png(name.constData(), reference.width(), reference.height(),
                                                        3, reference.constBits(), reference.bytesPerLine()) != 0; });
    if (old < 0 || QImage(path).convertToFormat(QImage::Format_RGB888) != reference) return 6;
    std::printf("rm-shot v1.2.0 PNG encoder %.1f ms, %lld bytes\n", old, static_cast<long long>(QFile(path).size()));
#endif
    return 0;
}
