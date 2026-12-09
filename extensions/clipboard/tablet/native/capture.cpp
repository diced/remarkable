#include "capture.h"

#if defined(__arm__) && defined(__linux__)
#include <QList>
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
}
#endif

QImage nativeCaptureImage(QObject *clipboard) {
#if defined(__arm__) && defined(__linux__)
    static const uintptr_t base = [] {
        uintptr_t address = 0;
        dl_iterate_phdr(identifyXochitl, &address);
        return address;
    }();
    if (!base || !clipboard || clipboard->thread() != QThread::currentThread()) return {};
    const auto *nativeMeta = reinterpret_cast<const QMetaObject *>(base + clipboardMetaObject);
    if (!clipboard->metaObject()->inherits(nativeMeta)) return {};
    const auto property = nativeMeta->property(nativeMeta->indexOfProperty("items"));
    const auto type = property.metaType();
    if (!type.isValid() || qstrcmp(type.name(), "QList<std::shared_ptr<SceneItem>>") != 0 ||
        type.sizeOf() != sizeof(SceneItems)) return {};

    // Keep the QVariant (and therefore the shared_ptr) alive through the
    // shallow QImage copy. Never pass a borrowed scene item to a worker.
    const QVariant value = property.read(clipboard);
    if (value.metaType() != type) return {};
    const auto &items = *static_cast<const SceneItems *>(value.constData());
    if (items.size() != 1 || !items.front()) return {};
    const auto *item = reinterpret_cast<const unsigned char *>(items.front().get());
    uintptr_t vtable = 0;
    std::memcpy(&vtable, item, sizeof(vtable));
    if (vtable != base + sceneImageVtable) return {};

    // The firmware's image resolver checks this ready flag with acquire
    // ordering before copying the cached QImage. No document lookup is needed.
    if (!__atomic_load_n(item + readyOffset, __ATOMIC_ACQUIRE)) return {};
    return *reinterpret_cast<const QImage *>(item + imageOffset);
#else
    (void)clipboard;
    return {};
#endif
}
