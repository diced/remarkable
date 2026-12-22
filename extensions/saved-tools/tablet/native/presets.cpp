#include "presets.h"

#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLockFile>
#include <QMap>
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
QString legacyId(const QVariantMap &pen, QMap<QByteArray, int> &occurrences) {
    // Signed and unsigned QRgb values can normalize to identical settings.
    // Keep the original ID for the first pen and distinguish later copies
    // deterministically until the first v2 write records their IDs.
    static const QUuid space(QStringLiteral("3980879c-0414-41ef-90c9-c44baeb84316"));
    auto bytes = QJsonDocument(QJsonObject::fromVariantMap(pen)).toJson(QJsonDocument::Compact);
    const int occurrence = occurrences[bytes]++;
    if (occurrence) bytes.append('\n').append(QByteArray::number(occurrence));
    return QUuid::createUuidV5(space, bytes).toString(QUuid::WithoutBraces);
}

int slotIndex(const QVariantList &entries, const QString &id) {
    for (int i = 0; i < entries.size(); ++i)
        if (entries.at(i).toMap().value("id").toString() == id) return i;
    return -1;
}

bool appendSlots(QVariantList &tools, int count, QVariantMap input) {
    input.remove("id");
    auto pen = normalized(QJsonObject::fromVariantMap(input));
    if (pen.isEmpty()) return false;
    while (tools.size() < count) {
        pen.insert("id", QUuid::createUuid().toString(QUuid::WithoutBraces));
        tools.append(pen);
    }
    return true;
}
}

PresetStore::PresetStore(QString path, QObject *parent)
    : QObject(parent), filePath(std::move(path)) {
    State saved;
    if (read(saved)) state = std::move(saved);
}

bool PresetStore::read(State &result) const {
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
    const auto count = root.value("visibleCount");
    if (!count.isUndefined() && !integer(count, 0, capacity)) return false;
    result.visibleCount = count.toInt(array.toArray().size());
    QMap<QByteArray, int> occurrences;
    for (const auto &value : array.toArray()) {
        auto object = value.toObject();
        QString id;
        if (!legacy) id = object.take("id").toString();
        auto pen = normalized(object);
        if (pen.isEmpty()) return false;
        if (legacy) id = legacyId(pen, occurrences);
        const QUuid uuid(id);
        if (uuid.isNull() || id != uuid.toString(QUuid::WithoutBraces) || slotIndex(result.tools, id) >= 0)
            return false;
        pen.insert("id", id);
        result.tools.append(pen);
    }
    return true;
}

void PresetStore::publish(State items) {
    if (items.visibleCount == state.visibleCount && items.tools == state.tools) return;
    state = std::move(items);
    emit entriesChanged();
}

bool PresetStore::change(const std::function<bool(State &)> &edit) {
    if (!QDir().mkpath(QFileInfo(filePath).absolutePath())) return false;
    QLockFile lock(filePath + ".lock");
    if (!lock.tryLock(0)) return false;
    State current;
    if (!read(current)) return false;
    State next = current;
    const bool accepted = edit(next);
    if (accepted && (next.visibleCount != current.visibleCount || next.tools != current.tools)) {
        QJsonObject root{{"version", 2}, {"tools", QJsonArray::fromVariantList(next.tools)}};
        if (next.visibleCount != next.tools.size()) root.insert("visibleCount", next.visibleCount);
        const QByteArray bytes = QJsonDocument(root).toJson(QJsonDocument::Compact);
        QSaveFile output(filePath);
        if (!output.open(QIODevice::WriteOnly) || output.write(bytes) != bytes.size() || !output.commit())
            return false;
    }
    lock.unlock();
    publish(accepted ? std::move(next) : std::move(current));
    return accepted;
}

bool PresetStore::setVisibleCount(int count) {
    if (count < 0 || count > capacity) return false;
    return change([count](State &s) {
        s.visibleCount = count;
        return true;
    });
}

// The library has no live pen models. Seed only missing slots once a notebook
// supplies a valid pen, retaining all hidden slots and their stable IDs.
bool PresetStore::initializeSlots(const QVariantMap &pen) {
    return change([&](State &s) {
        return s.tools.size() >= s.visibleCount || appendSlots(s.tools, s.visibleCount, pen);
    });
}

QString PresetStore::add(const QVariantMap &pen) {
    QString id;
    const bool saved = change([&](State &s) {
        if (s.visibleCount >= capacity) return false;
        ++s.visibleCount;
        if (s.tools.size() < s.visibleCount && !appendSlots(s.tools, s.visibleCount, pen)) return false;
        id = s.tools.at(s.visibleCount - 1).toMap().value("id").toString();
        return true;
    });
    return saved ? id : QString();
}

bool PresetStore::update(const QString &id, const QVariantMap &changes) {
    return change([&](State &s) {
        const int index = slotIndex(s.tools, id);
        if (index < 0 || index >= s.visibleCount) return false;
        QVariantMap fields = changes;
        const auto sourceId = fields.take("id");
        if (fields.isEmpty() || (sourceId.isValid() && sourceId.toString() != id)) return false;
        auto merged = s.tools.at(index).toMap();
        merged.remove("id");
        merged.insert(fields);
        auto pen = normalized(QJsonObject::fromVariantMap(merged));
        if (pen.isEmpty()) return false;
        pen.insert("id", id);
        s.tools[index] = pen;
        return true;
    });
}

bool PresetStore::remove(const QString &id) {
    return change([&](State &s) {
        const int index = slotIndex(s.tools, id);
        if (index < 0 || index >= s.visibleCount) return false;
        s.tools.removeAt(index);
        --s.visibleCount;
        return true;
    });
}
