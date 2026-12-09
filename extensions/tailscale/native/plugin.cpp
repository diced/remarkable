#include "status.h"
#include <QQmlExtensionPlugin>
#include <qqml.h>

class TailQuickPlugin final : public QQmlExtensionPlugin {
    Q_OBJECT
    Q_PLUGIN_METADATA(IID QQmlExtensionInterface_iid)
public:
    void registerTypes(const char *uri) override {
        qmlRegisterType<TailnetStatus>(uri, 1, 0, "TailnetStatus");
    }
};
#include "plugin.moc"
