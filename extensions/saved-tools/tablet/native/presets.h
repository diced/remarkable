#pragma once

#include <QObject>
#include <QVariantList>
#include <QVariantMap>
#include <functional>

// Each QML engine has its own singleton wrapper over this shared slot list.
class PresetStore final : public QObject {
    Q_OBJECT
public:
    static constexpr int capacity = 5;
    explicit PresetStore(QString path, QObject *parent = nullptr);
    QVariantList entries() const { return state.tools.mid(0, state.visibleCount); }
    int visibleCount() const { return state.visibleCount; }
    bool setVisibleCount(int count);
    bool initializeSlots(const QVariantMap &pen);
    QString add(const QVariantMap &pen);
    bool update(const QString &id, const QVariantMap &changes);
    bool remove(const QString &id);
signals:
    void entriesChanged();
private:
    struct State {
        QVariantList tools;
        int visibleCount = 0;
    };
    bool read(State &result) const;
    bool change(const std::function<bool(State &)> &edit);
    void publish(State items);

    QString filePath;
    State state;
};
