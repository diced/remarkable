#include "capture.h"

#if defined(__arm__) && defined(__linux__)
#include <QList>
#include <QMetaMethod>
#include <QMetaProperty>
#include <QObject>
#include <QThread>
#include <QVariant>
#include <cstdint>
#include <cstring>
#include <link.h>
#include <memory>

class SceneItem;

namespace {
using SceneItems = QList<std::shared_ptr<SceneItem>>;

// ELF-relative addresses from the RM2 3.29.2.1 executable. Its Capture Tool
// clips the rendered page to the stroke and puts one cloned SceneImageItem in
// Clipboard.items. The clone resolves and copies its QImage before publication.
constexpr uintptr_t clipboardMetaObject = 0x1633938;
constexpr uintptr_t sceneImageVtable = 0x1629468;
constexpr size_t imageOffset = 0xc4;
constexpr size_t readyOffset = 0xd0;
static_assert(sizeof(QImage) == readyOffset - imageOffset);
static_assert(sizeof(std::shared_ptr<SceneItem>) == 8);

int identifyXochitl(dl_phdr_info *module, size_t, void *result) {
    if (module->dlpi_name && module->dlpi_name[0]) return 0;
    // Compare this executable's complete NT_GNU_BUILD_ID note before using
    // its class metadata or offsets. Other executables fail closed.
    constexpr unsigned char note[] = {
        4, 0, 0, 0, 20, 0, 0, 0, NT_GNU_BUILD_ID, 0, 0, 0, 'G', 'N', 'U', 0,
        0xd5, 0xba, 0xbe, 0x9a, 0x06, 0x5d, 0x54, 0x1e, 0x38, 0xc8,
        0xa6, 0x31, 0xad, 0x7d, 0xab, 0x37, 0x2b, 0x6c, 0x68, 0x17
    };
    for (int i = 0; i < module->dlpi_phnum; ++i) {
        const auto &header = module->dlpi_phdr[i];
        if (header.p_type == PT_NOTE && header.p_vaddr == 0x194 && header.p_memsz == sizeof(note)) {
            const void *actual = reinterpret_cast<const void *>(module->dlpi_addr + header.p_vaddr);
            if (std::memcmp(actual, note, sizeof(note)) == 0)
                *static_cast<uintptr_t *>(result) = module->dlpi_addr;
            break;
        }
    }
    return 1;
}
uintptr_t xochitlBase() {
    static const uintptr_t base = [] {
        uintptr_t address = 0;
        dl_iterate_phdr(identifyXochitl, &address);
        return address;
    }();
    return base;
}

// 3.29.2.1 Line is a value type. The capture renderer reads only the path
// and cached bounds. The input is ours, never a pointer to an editable stroke.
#pragma pack(push, 1)
struct PathPoint {
    float x, y;
    quint16 speed = 0, width = 4;
    quint8 direction = 0, pressure = 255;
};
#pragma pack(pop)
struct PageOutline {
    int tool = 11; // Line.SelectionTool
    int color = 0;
    quint32 argb = 0xff000000;
    QList<PathPoint> points;
    double thickness = 1;
    quint32 flags = 0;
    QRectF bounds;
};
static_assert(sizeof(PathPoint) == 14 && sizeof(PageOutline) == 72);
static_assert(offsetof(PageOutline, points) == 12 && offsetof(PageOutline, bounds) == 40);
}
#endif

bool requestNativePage(QObject *controller, const QRectF &bounds) {
#if defined(__arm__) && defined(__linux__)
    const auto base = xochitlBase();
    if (!base || !controller || controller->thread() != QThread::currentThread()) return false;
    if (!controller->inherits("SceneController")) return false;
    const auto *meta = controller->metaObject();
    const auto method = meta->method(meta->indexOfMethod("createImageSnippetFromStroke(Line,double)"));
    if (!method.isValid()) return false;
    const auto line = method.parameterMetaType(0);
    const auto *gadget = line.metaObject();
    if (!gadget || qstrcmp(gadget->className(), "Line") || line.sizeOf() != sizeof(PageOutline)) return false;

    PageOutline outline;
    outline.bounds = bounds;
    const float l = bounds.left(), t = bounds.top(), r = bounds.right(), b = bounds.bottom();
    outline.points = {{l,t}, {r,t}, {r,b}, {l,b}, {l,t}};
    const auto read = [&](const char *key) {
        return gadget->property(gadget->indexOfProperty(key)).readOnGadget(&outline);
    };
    if (!read("isSelectionTool").toBool() || read("pointCount").toInt() != 5 ||
        read("boundingRect").toRectF() != bounds) return false;
    const double scale = 1;
    return method.invoke(controller, Qt::DirectConnection,
                         QGenericArgument("Line", &outline), QGenericArgument("double", &scale));
#else
    (void)controller; (void)bounds;
    return false;
#endif
}

QImage nativeCaptureImage(QObject *clipboard) {
#if defined(__arm__) && defined(__linux__)
    const auto base = xochitlBase();
    if (!base || !clipboard || clipboard->thread() != QThread::currentThread()) return {};
    const auto *nativeMeta = reinterpret_cast<const QMetaObject *>(base + clipboardMetaObject);
    if (!clipboard->metaObject()->inherits(nativeMeta)) return {};
    const auto property = nativeMeta->property(nativeMeta->indexOfProperty("items"));
    return nativeCaptureImage(property.read(clipboard));
#else
    (void)clipboard;
    return {};
#endif
}

QImage nativeCaptureImage(const QVariant &value) {
#if defined(__arm__) && defined(__linux__)
    const auto base = xochitlBase();
    if (!base) return {};
    // Keep the QVariant (and therefore the shared_ptr) alive through the
    // shallow QImage copy. Never pass a borrowed scene item to a worker.
    const auto *meta = reinterpret_cast<const QMetaObject *>(base + clipboardMetaObject);
    const auto type = meta->property(meta->indexOfProperty("items")).metaType();
    if (!type.isValid() || qstrcmp(type.name(), "QList<std::shared_ptr<SceneItem>>") != 0 ||
        type.sizeOf() != sizeof(SceneItems)) return {};
    std::shared_ptr<SceneItem> captured;
    if (value.metaType() == type) {
        const auto &items = *static_cast<const SceneItems *>(value.constData());
        if (items.size() == 1) captured = items.front();
    } else if (value.metaType().id() == QMetaType::QVariantList) {
        // Passing a native sequence through QML can unpack the list.
        const auto list = value.toList();
        if (list.size() != 1 || !list.front().isValid() ||
            qstrcmp(list.front().typeName(), "std::shared_ptr<SceneItem>") != 0 ||
            list.front().metaType().sizeOf() != sizeof(captured)) return {};
        captured = *static_cast<const std::shared_ptr<SceneItem> *>(list.front().constData());
    }
    if (!captured) return {};
    const auto *item = reinterpret_cast<const unsigned char *>(captured.get());
    uintptr_t vtable = 0;
    std::memcpy(&vtable, item, sizeof(vtable));
    if (vtable != base + sceneImageVtable) return {};

    // The firmware's image resolver checks this ready flag with acquire
    // ordering before copying the cached QImage. No document lookup is needed.
    if (!__atomic_load_n(item + readyOffset, __ATOMIC_ACQUIRE)) return {};
    return *reinterpret_cast<const QImage *>(item + imageOffset);
#else
    (void)value;
    return {};
#endif
}
