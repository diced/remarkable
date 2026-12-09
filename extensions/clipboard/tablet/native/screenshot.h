#pragma once

#include <QImage>
#include <QString>

namespace Screenshot {
// Snapshot the installed framebuffer provider's published surface on the GUI thread.
QImage snapshot();
// Encode an owned copy off the GUI thread. Publish only a completely written PNG.
bool writePng(const QImage &frame, const QString &path);
}
