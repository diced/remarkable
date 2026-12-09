#include "presets.h"

#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLockFile>
#include <QSaveFile>
#include <QUuid>
#include <cmath>
#include <cstdint>
#include <utility>

namespace {
constexpr int maximumFileSize = 4096;

// Canonical representation of the tablet's pen properties. The color signal
// uses a signed int, while a QRgb can arrive in QML as an unsigned number.
bool integer(const QJsonValue &value, double minimum, double maximum) {
    const double number = value.toDouble();
    return value.isDouble() && number >= minimum && number <= maximum && std::trunc(number) == number;
}

QVariantMap normalized(const QJsonObject &object) {
    const auto tool = object.value("tool");
    const auto color = object.value("color");
    const auto argb = object.value("colorCode");
    const auto width = object.value("thickness");
    const auto snap = object.value("snapHighlighterToText");
    if (object.size() != 5 || !integer(tool, 0, INT32_MAX) || !integer(color, INT32_MIN, INT32_MAX) ||
        !integer(argb, INT32_MIN, UINT32_MAX) || !width.isDouble() || !std::isfinite(width.toDouble()) ||
        width.toDouble() < 0 || !snap.isBool()) return {};
    const qint64 bits = qint64(argb.toDouble());
    const quint32 colorCode = quint32(bits);
    return {{"tool", tool.toInt()}, {"color", color.toInt()}, {"colorCode", colorCode},
            {"thickness", width.toDouble()}, {"snapHighlighterToText", snap.toBool()}};
}
QString legacyId(const QVariantMap &pen) {
    // V1 disallowed duplicate pens. A name-based UUID therefore identifies the
    // same legacy entry across readers, even before the first v2 write.
    static const QUuid space(QStringLiteral("3980879c-0414-41ef-90c9-c44baeb84316"));
    const auto bytes = QJsonDocument(QJsonObject::fromVariantMap(pen)).toJson(QJsonDocument::Compact);
    return QUuid::createUuidV5(space, bytes).toString(QUuid::WithoutBraces);
}

int slotIndex(const QVariantList &entries, const QString &id) {
    for (int i = 0; i < entries.size(); ++i)
        if (entries.at(i).toMap().value("id").toString() == id) return i;
    return -1;
}
}

PresetStore::PresetStore(QString path, QObject *parent)
    : QObject(parent), filePath(std::move(path)) {
    QVariantList saved;
    if (read(saved)) tools = std::move(saved);
}

bool PresetStore::read(QVariantList &result) const {
    const bool legacy = !QFileInfo::exists(filePath);
    QFile file(legacy ? QFileInfo(filePath).dir().filePath("presets.json") : filePath);
    if (!file.exists()) return legacy;
    if (!file.open(QIODevice::ReadOnly)) return false;
    const auto bytes = file.read(maximumFileSize + 1);
    if (bytes.size() > maximumFileSize || !file.atEnd() || file.error() != QFile::NoError) return false;
    const auto doc = QJsonDocument::fromJson(bytes);
    if (!doc.isObject()) return false;
    const auto root = doc.object();
    const auto array = root.value("tools");
    if (root.value("version") != QJsonValue(legacy ? 1 : 2) || !array.isArray() ||
        array.toArray().size() > capacity) return false;
    for (const auto &value : array.toArray()) {
        auto object = value.toObject();
        QString id;
        if (!legacy) id = object.take("id").toString();
        auto pen = normalized(object);
        if (pen.isEmpty()) return false;
        if (legacy) id = legacyId(pen);
        const QUuid uuid(id);
        if (uuid.isNull() || id != uuid.toString(QUuid::WithoutBraces) || slotIndex(result, id) >= 0)
            return false;
        pen.insert("id", id);
        result.append(pen);
    }
    return true;
}

void PresetStore::publish(QVariantList items) {
    if (items == tools) return;
    tools = std::move(items);
    emit entriesChanged();
}

QString PresetStore::change(Action action, const QString &id, QVariantMap input) {
    if (id.isEmpty() || !QDir().mkpath(QFileInfo(filePath).absolutePath())) return {};
    QLockFile lock(filePath + ".lock");
    if (!lock.tryLock(0)) return {};
    QVariantList current;
    if (!read(current)) return {};
    const int index = slotIndex(current, id);
    if ((action == Action::Add && (current.size() >= capacity || index >= 0)) ||
        (action != Action::Add && index < 0)) {
        lock.unlock();
        publish(std::move(current));
        return {};
    }
    bool changed = true;
    if (action == Action::Remove) {
        current.removeAt(index);
    } else {
        // Adding can clone an entry, including its ID. Updating always targets
        // the supplied ID and merges only the changed fields under the file lock.
        const auto sourceId = input.take("id");
        if (input.isEmpty() || (action == Action::Update && sourceId.isValid() && sourceId.toString() != id))
            return {};
        QVariantMap merged;
        if (action == Action::Update) {
            merged = current.at(index).toMap();
            merged.remove("id");
        }
        merged.insert(input);
        auto pen = normalized(QJsonObject::fromVariantMap(merged));
        if (pen.isEmpty()) return {};
        pen.insert("id", id);
        if (action == Action::Add) {
            current.append(pen);
        } else {
            changed = current.at(index) != pen;
            current[index] = pen;
        }
    }

    if (changed) {
        const QJsonDocument document(QJsonObject{{"version", 2}, {"tools", QJsonArray::fromVariantList(current)}});
        const QByteArray bytes = document.toJson(QJsonDocument::Compact);
        QSaveFile output(filePath);
        if (!output.open(QIODevice::WriteOnly) || output.write(bytes) != bytes.size() || !output.commit())
            return {};
    }
    lock.unlock();
    publish(std::move(current));
    return id;
}

QString PresetStore::add(const QVariantMap &pen) {
    return change(Action::Add, QUuid::createUuid().toString(QUuid::WithoutBraces), pen);
}

bool PresetStore::update(const QString &id, const QVariantMap &changes) {
    return !change(Action::Update, id, changes).isEmpty();
}

bool PresetStore::remove(const QString &id) {
    return !change(Action::Remove, id, {}).isEmpty();
}
