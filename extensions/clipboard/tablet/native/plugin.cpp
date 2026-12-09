#include "link.h"
#include <QQmlEngine>
#include <QQmlExtensionPlugin>

class Actions final : public QObject {
    Q_OBJECT
public:
    Q_INVOKABLE void requestScreenshot() { Link::requestAtHost(); }
};

class RMUCPlugin final : public QQmlExtensionPlugin {
    Q_OBJECT
    Q_PLUGIN_METADATA(IID QQmlExtensionInterface_iid)
public:
    void registerTypes(const char *uri) override {
        qmlRegisterSingletonType<Actions>(uri,1,0,"Actions",[](QQmlEngine *, QJSEngine *) -> QObject * {
            return new Actions;
        });
        qmlRegisterSingletonType<Link>(uri,1,0,"Link",[](QQmlEngine *, QJSEngine *) -> QObject * {
            return new Link;
        });
    }
};
#include "plugin.moc"
