#pragma once

#include <QByteArray>
#include <QImage>

namespace Screenshot {
// Snapshot the installed framebuffer provider's published surface on the GUI thread.
QImage snapshot();
// Encode an owned framebuffer copy off the GUI thread, without touching storage.
QByteArray encodeFrame(const QImage &frame);
// Lossless in-memory PNG for a rendered page, including alpha if present.
QByteArray encodePage(const QImage &page);
}
