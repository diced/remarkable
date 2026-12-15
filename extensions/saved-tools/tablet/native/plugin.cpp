#include "presets.h"
#include <QCoreApplication>
#include <QDir>
#include <QQmlExtensionPlugin>
#include <qqml.h>

class Presets final : public QObject {
    Q_OBJECT
    Q_PROPERTY(int capacity READ capacity CONSTANT)
    Q_PROPERTY(int visibleCount READ visibleCount NOTIFY entriesChanged)
    Q_PROPERTY(QVariantList entries READ entries NOTIFY entriesChanged)
public:
    explicit Presets(PresetStore *store) : data(store) {
        connect(data, &PresetStore::entriesChanged, this, &Presets::entriesChanged);
    }
    int capacity() const { return PresetStore::capacity; }
    int visibleCount() const { return data->visibleCount(); }
    QVariantList entries() const { return data->entries(); }
    Q_INVOKABLE bool setVisibleCount(int count) { return data->setVisibleCount(count); }
    Q_INVOKABLE bool initializeSlots(const QVariantMap &pen) { return data->initializeSlots(pen); }
    Q_INVOKABLE QString add(const QVariantMap &pen) { return data->add(pen); }
    Q_INVOKABLE bool update(const QString &id, const QVariantMap &changes) { return data->update(id, changes); }
    Q_INVOKABLE bool remove(const QString &id) { return data->remove(id); }
signals:
    void entriesChanged();
private:
    PresetStore *data;
};

class SavedToolsPlugin final : public QQmlExtensionPlugin {
    Q_OBJECT
    Q_PLUGIN_METADATA(IID QQmlExtensionInterface_iid)
public:
    void registerTypes(const char *uri) override {
        qmlRegisterSingletonType<Presets>(uri, 1, 0, "Presets", [](QQmlEngine *, QJSEngine *) -> QObject * {
            static auto *store = new PresetStore(
                QDir::home().filePath(".local/state/saved-tools/slots.json"), QCoreApplication::instance());
            return new Presets(store);
        });
    }
};
#include "plugin.moc"
