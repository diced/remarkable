#pragma once

#include <QImage>

class QObject;
class QVariant;

// Returns the raster from a single native Capture Tool clipboard item.
QImage nativeCaptureImage(QObject *clipboard);
QImage nativeCaptureImage(const QVariant &items);

// Start the same async capture with a page-sized outline in scene coordinates.
bool requestNativePage(QObject *controller, const QRectF &bounds);
