#include "presets.h"

#include <QCoreApplication>
#include <QDir>
#include <QFile>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLockFile>
#include <QQmlComponent>
#include <QQmlEngine>
#include <QTemporaryDir>
#include <limits>
#include <memory>

#define CHECK(condition) do { if (!(condition)) qFatal("Failed at line %d: %s", __LINE__, #condition); } while (false)

static QVariantMap pen(int tool, qint64 colorCode = 0xffaabbcc) {
    return {{"tool", tool}, {"thickness", 1.125}, {"color", 2}, {"colorCode", colorCode},
            {"snapHighlighterToText", false}};
}

static QByteArray readFile(const QString &path) {
    QFile file(path);
    CHECK(file.open(QIODevice::ReadOnly));
    return file.readAll();
}

static void writeFile(const QString &path, const QByteArray &contents) {
    QFile file(path);
    CHECK(file.open(QIODevice::WriteOnly | QIODevice::Truncate));
    CHECK(file.write(contents) == contents.size());
}

static void legacyDuplicates(const QString &firstId) {
    QTemporaryDir dir;
    CHECK(dir.isValid());
    const auto path = dir.filePath("slots.json");
    const auto legacy = dir.filePath("presets.json");
    const QVariantList pens{pen(11, -5588020), pen(11), pen(14), pen(11)};
    const auto bytes = QJsonDocument(QJsonObject{{"version", 1}, {"tools", QJsonArray::fromVariantList(pens)}})
                           .toJson(QJsonDocument::Compact);
    writeFile(legacy, bytes);
    PresetStore first(path), other(path);
    const auto entries = first.entries();
    CHECK(entries.size() == 4 && other.entries() == entries && !QFile::exists(path));
    const auto id = [&](int i) { return entries.at(i).toMap().value("id").toString(); };
    CHECK(id(0) == firstId && id(0) != id(1) && id(0) != id(3) && id(1) != id(3));
    CHECK(first.setVisibleCount(1) && !other.update(id(1), {{"tool", 15}}));
    CHECK(other.entries() == entries.mid(0, 1));
    CHECK(other.setVisibleCount(4) && other.entries() == entries);
    CHECK(first.update(id(1), {{"thickness", 3.0}}));
    PresetStore saved(path);
    CHECK(saved.entries() == first.entries() && readFile(legacy) == bytes);
    CHECK(saved.entries()[1].toMap()["thickness"] == 3.0 && saved.entries()[1].toMap()["id"] == id(1));
    CHECK(saved.entries()[0] == entries[0] && saved.entries().mid(2) == entries.mid(2));

    // A v2 file already has authoritative IDs. Never repair or overwrite a collision.
    const auto invalid = QJsonDocument(QJsonObject{{"version", 2}, {"tools", QJsonArray::fromVariantList(
        QVariantList{entries[0], entries[0]})}}).toJson(QJsonDocument::Compact);
    writeFile(path, invalid);
    PresetStore damaged(path);
    CHECK(damaged.entries().isEmpty() && !damaged.setVisibleCount(2) && readFile(path) == invalid);
}

static QObject *makeView(QQmlEngine &engine, const QString &ui) {
    QQmlComponent view(&engine);
    view.setData(R"QML(import QtQml
import "native" 1.0 as Native
QtObject {
    property var entries: Native.Presets.entries
    property int count: entries.length
    property double width: count ? entries[0].thickness : 0
    property var pen: ({tool: 3, color: 2, colorCode: 0xffaabbcc, thickness: 1.125, snapHighlighterToText: false})
    function add() { return Native.Presets.add(pen) }
    function edit() { return Native.Presets.update(entries[0].id, {thickness: 1.75}) }
    function drop() { return Native.Presets.remove(entries[0].id) }
})QML", QUrl::fromLocalFile(QDir(ui).filePath("Test.qml")));
    auto *result = view.create();
    if (!result) qFatal("%s", qPrintable(view.errorString()));
    return result;
}

int main(int argc, char **argv) {
    QCoreApplication app(argc, argv);
    CHECK(argc == 2);
    QTemporaryDir tmp;
    CHECK(tmp.isValid());
    const QString path = tmp.filePath("slots.json");
    PresetStore empty(path);
    CHECK(empty.entries().isEmpty() && !QFile::exists(path));

    // Exercise the format shipped by the previous release. IDs remain stable
    // until migration is materialized by the first successful change.
    const QString oldPath = tmp.filePath("presets.json");
    const auto original = QJsonDocument(QJsonObject{{"version", 1}, {"tools", QJsonArray::fromVariantList(
        QVariantList{pen(11,-5588020), pen(14)})}}).toJson(QJsonDocument::Compact);
    writeFile(oldPath, original);
    PresetStore store(path), other(path);
    CHECK(store.entries() == other.entries() && store.entries().size() == 2 && !QFile::exists(path));
    const auto first = store.entries()[0].toMap();
    const QString a = first.value("id").toString();
    const QString b = store.entries()[1].toMap().value("id").toString();
    CHECK(!a.isEmpty() && !b.isEmpty() && a != b && first.value("colorCode").toLongLong() == 0xffaabbcc);
    legacyDuplicates(a);
    const QString c = store.add(first);
    CHECK(!c.isEmpty() && c != a && c != b && store.entries().size() == 3);
    CHECK(readFile(oldPath) == original);
    // A store opened with the previous three-slot limit can grow without
    // changing the established slots, even when another reader has stale data.
    const auto existing = store.entries();
    PresetStore expanded(path);
    CHECK(expanded.entries() == existing);
    const QString d = expanded.add(pen(19));
    const QString e = other.add(pen(21));
    CHECK(!d.isEmpty() && !e.isEmpty() && d != e);
    CHECK(other.entries().size() == 5 && other.entries().mid(0, 3) == existing);
    CHECK(other.entries()[3].toMap().value("id") == d && other.entries()[4].toMap().value("id") == e);
    PresetStore full(path);
    CHECK(full.entries() == other.entries());
    const auto atCapacity = readFile(path);
    CHECK(expanded.add(pen(22)).isEmpty() && expanded.entries() == full.entries());
    CHECK(readFile(path) == atCapacity);
    CHECK(full.remove(d) && full.remove(e) && full.entries() == existing);

    // Partial edits from two readers merge on disk, preserving other fields and slot order.
    CHECK(store.update(c, {{"thickness", 2.375}}));
    CHECK(other.update(c, {{"colorCode", -1}, {"color", 7}, {"snapHighlighterToText", true}}));
    const auto last = other.entries().last().toMap();
    CHECK(last.value("id") == c && last.value("tool") == 11 && last.value("thickness") == 2.375);
    CHECK(last.value("snapHighlighterToText").toBool() && last.value("colorCode").toLongLong() == 0xffffffff);
    CHECK(other.entries().first() == first);
    CHECK(store.remove(a));
    CHECK(!other.update(a, {{"tool", 4}}) && other.entries() == store.entries());
    CHECK(store.entries().size() == 2 && store.entries()[0].toMap().value("id") == b && store.entries()[1] == last);
    PresetStore reopened(path);
    CHECK(reopened.entries() == store.entries());
    CHECK(!reopened.update(c, {{"id", b}, {"color", 1}}));
    CHECK(!reopened.update(c, {{"unknown", 17}}));
    CHECK(!reopened.update(c, {}));
    CHECK(reopened.add({}).isEmpty());
    for (const QVariant &width : QVariantList{-1, true, "1", std::numeric_limits<double>::quiet_NaN()})
        CHECK(!reopened.update(c, {{"thickness", width}}));
    CHECK(!reopened.remove(a) && !reopened.remove(""));
    CHECK(reopened.entries().last().toMap() == last);
    QLockFile writer(path + ".lock");
    CHECK(writer.tryLock(0) && !reopened.remove(c));
    writer.unlock();
    CHECK(reopened.remove(c) && reopened.remove(b));
    PresetStore cleared(path);
    CHECK(cleared.entries().isEmpty() && QFile::exists(path) && readFile(oldPath) == original);

    writeFile(path, "broken");
    PresetStore damaged(path);
    CHECK(damaged.entries().isEmpty() && damaged.add(pen(15)).isEmpty() && !other.remove(b));
    CHECK(readFile(path) == "broken");

    // Each QML engine owns its wrapper. Edits immediately notify both engines.
    QQmlEngine engine1, engine2;
    std::unique_ptr<QObject> view1(makeView(engine1, argv[1])), view2(makeView(engine2, argv[1]));
    QVariant result;
    CHECK(QMetaObject::invokeMethod(view1.get(), "add", Q_RETURN_ARG(QVariant, result)) && !result.toString().isEmpty());
    CHECK(view1->property("count").toInt() == 1 && view2->property("count").toInt() == 1);
    CHECK(QMetaObject::invokeMethod(view2.get(), "edit", Q_RETURN_ARG(QVariant, result)) && result.toBool());
    CHECK(view1->property("width").toDouble() == 1.75 && view2->property("width").toDouble() == 1.75);
    CHECK(QMetaObject::invokeMethod(view2.get(), "drop", Q_RETURN_ARG(QVariant, result)) && result.toBool());
    CHECK(view1->property("count").toInt() == 0 && view2->property("count").toInt() == 0);
    puts("Passed five-slot capacity, slot migration, duplicate pens, independent edits and ordering, persistence, lock contention, damage handling and QML engine updates.");
}
