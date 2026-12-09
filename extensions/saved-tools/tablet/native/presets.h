#pragma once

#include <QObject>
#include <QVariantList>
#include <QVariantMap>

// Each QML engine has its own singleton wrapper over this shared slot list.
class PresetStore final : public QObject {
    Q_OBJECT
public:
    static constexpr int capacity = 5;
    explicit PresetStore(QString path, QObject *parent = nullptr);
    const QVariantList &entries() const { return tools; }
    QString add(const QVariantMap &pen);
    bool update(const QString &id, const QVariantMap &changes);
    bool remove(const QString &id);
signals:
    void entriesChanged();
private:
    enum class Action { Add, Update, Remove };
    bool read(QVariantList &result) const;
    QString change(Action action, const QString &id, QVariantMap input);
    void publish(QVariantList items);

    QString filePath;
    QVariantList tools;
};
