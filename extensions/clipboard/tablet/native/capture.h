#pragma once

#include <QImage>

class QObject;

// Returns the raster from a single native Capture Tool clipboard item.
QImage nativeCaptureImage(QObject *clipboard);
