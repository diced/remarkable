#include "screenshot.h"

#include <QBuffer>
#include <QColorSpace>
#include <QHash>
#include <QImageWriter>
#ifdef __linux__
#include <dlfcn.h>
#endif

namespace {
#ifdef __linux__
// Public framebuffer-spy 0.2.0 ABI (framebuffer-spy/framebuffer-spy.h).
struct FramebufferConfig {
    void *address;
    int width, height, type, bytesPerLine;
    bool requiresReload;
};
#endif

QRgb rgb565(quint16 pixel) {
    // Use the same integer expansion as rm-shot, including intermediate shades.
    return qRgb((pixel >> 11) * 255 / 31, ((pixel >> 5) & 63) * 255 / 63, (pixel & 31) * 255 / 31);
}

QImage rgbImage(const QImage &frame) {
    QImage image(frame.size(), QImage::Format_RGB888);
    if (image.isNull()) return {};
    for (int y = 0; y < frame.height(); ++y) {
        const auto *row = reinterpret_cast<const quint16 *>(frame.constScanLine(y));
        auto *out = image.scanLine(y);
        for (int x = 0; x < frame.width(); ++x) {
            const auto color = rgb565(row[x]);
            *out++ = qRed(color);
            *out++ = qGreen(color);
            *out++ = qBlue(color);
        }
    }
    return image;
}

QRgb opaqueColor(quint16 raw) { return rgb565(raw); }
QRgb opaqueColor(quint32 raw) { return raw | 0xff000000; }

template<typename Pixel, bool preserveAlpha = false>
QImage indexedImage(const QImage &frame) {
    QImage indexed(frame.size(), QImage::Format_Indexed8);
    if (indexed.isNull()) return {};
    QHash<quint32, int> indices;
    indices.reserve(256);
    QList<QRgb> colors;
    colors.reserve(256);
    quint32 previous = 0;
    int index = -1;
    for (int y = 0; y < frame.height(); ++y) {
        const auto *row = reinterpret_cast<const Pixel *>(frame.constScanLine(y));
        auto *out = indexed.scanLine(y);
        for (int x = 0; x < frame.width(); ++x) {
            // Framebuffer padding is not alpha. Native captures may have real transparency.
            const quint32 key = preserveAlpha ? row[x] : row[x] & 0x00ffffff;
            if (key != previous || index < 0) {
                const auto it = indices.constFind(key);
                if (it == indices.constEnd()) {
                    if (colors.size() == 256) return {};
                    index = int(colors.size());
                    indices.insert(key, index);
                    if constexpr (preserveAlpha)
                        colors.append(frame.format() == QImage::Format_ARGB32_Premultiplied ? qUnpremultiply(key) : key);
                    else
                        colors.append(opaqueColor(Pixel(key)));
                } else {
                    index = it.value();
                }
                previous = key;
            }
            out[x] = uchar(index);
        }
    }
    indexed.setColorTable(colors);
    indexed.setColorSpace(frame.colorSpace());
    return indexed;
}

QImage pngImage(const QImage &frame) {
    // Only use a palette when it represents every visible color exactly.
    if (frame.format() == QImage::Format_RGB32) {
        auto indexed = indexedImage<quint32>(frame);
        return indexed.isNull() ? frame.convertToFormat(QImage::Format_RGB888) : indexed;
    }
    if (frame.format() == QImage::Format_RGB16) {
        auto indexed = indexedImage<quint16>(frame);
        return indexed.isNull() ? rgbImage(frame) : indexed;
    }
    return {};
}

QByteArray encodePng(const QImage &image) {
    if (image.isNull()) return {};
    QByteArray png;
    QBuffer buffer(&png);
    buffer.open(QIODevice::WriteOnly);
    QImageWriter writer(&buffer, "png");
    writer.setCompression(12); // Qt maps 0..100 to zlib 0..9. This selects level 1.
    if (!writer.write(image)) return {};
    return png;
}
}

QByteArray Screenshot::encodePage(const QImage &page) {
    QImage indexed;
    if (page.format() == QImage::Format_RGB32)
        indexed = indexedImage<quint32>(page);
    else if (page.format() == QImage::Format_ARGB32 || page.format() == QImage::Format_ARGB32_Premultiplied)
        indexed = indexedImage<quint32, true>(page);
    return encodePng(indexed.isNull() ? page : indexed);
}

QImage Screenshot::snapshot() {
#ifdef __linux__
    // Use only the provider already loaded by XOVI. The optional backend must
    // never load another instance or retain a borrowed framebuffer across frames.
    void *handle = dlopen("/home/root/xovi/extensions.d/framebuffer-spy.so", RTLD_LAZY | RTLD_NOLOAD);
    if (!handle) return {};
    auto config = reinterpret_cast<FramebufferConfig (*)()>(dlsym(handle, "getFramebufferConfig"));
    QImage frame;
    if (config) {
        const auto fb = config();
        const bool rgb565 = fb.type == 1 && fb.bytesPerLine == 2808;
        const bool rgb32 = fb.type == 2 && fb.bytesPerLine == 5616;
        if (fb.address && fb.width == 1404 && fb.height == 1872 && !fb.requiresReload && (rgb565 || rgb32)) {
            const QImage view(static_cast<const uchar *>(fb.address), fb.width, fb.height, fb.bytesPerLine,
                              rgb565 ? QImage::Format_RGB16 : QImage::Format_RGB32);
            frame = view.copy();
        }
    }
    dlclose(handle);
    return frame;
#else
    return {};
#endif
}

QByteArray Screenshot::encodeFrame(const QImage &frame) {
    return encodePng(pngImage(frame));
}
