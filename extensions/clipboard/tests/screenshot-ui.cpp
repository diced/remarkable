// Run with screenshot-offscreen.sh in a disposable Linux Qt container.
#include <QDir>
#include <QFile>
#include <QGuiApplication>
#include <QImage>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLibrary>
#include <QLocalServer>
#include <QLocalSocket>
#include <QQmlComponent>
#include <QQmlEngine>
#include <QQuickWindow>
#include <QSignalSpy>
#include <QTemporaryDir>
#include <QTest>
#include <QTimer>
#include <cstdio>

class TestBroker : public QObject {
    Q_OBJECT
    Q_PROPERTY(QStringList listeningFor MEMBER listeningFor)
public:
    QStringList listeningFor;
    static inline int requests = 0;
    Q_INVOKABLE QString sendSimpleSignal(const QString &name, const QString &parameter) {
        if (name != "takeScreenshot" || !parameter.endsWith(",0")) return "failed";
        ++requests;
        const auto filename = parameter.chopped(2) + "/screenshot_fallback.png";
        QTimer::singleShot(5, this, [this, filename] {
            QImage image(4, 3, QImage::Format_RGB32);
            image.fill(Qt::blue);
            if (!image.save(filename)) qFatal("Could not create fallback screenshot");
            if (!listeningFor.contains("screenshotComplete")) qFatal("Missing completion listener");
            for (const auto &path : {QStringLiteral("/elsewhere/unrelated.png"), filename}) {
                QVariant ignored;
                if (!QMetaObject::invokeMethod(this, "onSignalReceived", Q_RETURN_ARG(QVariant, ignored),
                        Q_ARG(QVariant, "screenshotComplete"), Q_ARG(QVariant, path)))
                    qFatal("Could not deliver capture completion");
            }
        });
        return "success";
    }
};

static void sendState(QLocalSocket *client, bool paused, const QString &ack = {}) {
    const QJsonObject state{{"op","state"},{"paired",true},{"mac",true},{"paused",paused},{"ack",ack}};
    client->write(QJsonDocument(state).toJson(QJsonDocument::Compact) + '\n');
}

int main(int argc, char **argv) {
    QGuiApplication app(argc, argv);
    if (argc != 2) return 1;
    QTemporaryDir temp;
    if (!temp.isValid()) return 1;
    const auto pictures = temp.filePath("screenshots");
    qputenv("RMUC_SCREENSHOT_DIR", QFile::encodeName(pictures));
    qputenv("RMUC_GUI_SOCKET", QFile::encodeName(temp.filePath("bridge.sock")));

    QLibrary provider("/home/root/xovi/extensions.d/framebuffer-spy.so");
    const auto present = reinterpret_cast<void (*)(bool)>(provider.resolve("presentPanel"));
    const auto setReload = reinterpret_cast<void (*)(bool)>(provider.resolve("setReload"));
    if (!present || !setReload) return 2;

    QList<QByteArray> transferred;
    QLocalServer server;
    QLocalSocket *client = nullptr;
    QObject::connect(&server, &QLocalServer::newConnection, [&] {
        client = server.nextPendingConnection();
        sendState(client, false);
        QObject::connect(client, &QLocalSocket::readyRead, [&] {
            while (client->canReadLine()) {
                const auto item = QJsonDocument::fromJson(client->readLine()).object();
                if (item["op"] != "item") continue;
                if (item["kind"] != "png" || !item["manual"].toBool()) qFatal("Expected manual PNG");
                transferred.append(QByteArray::fromBase64(item["data"].toString().toLatin1()));
                sendState(client, false, item["id"].toString());
            }
        });
    });
    if (!server.listen(temp.filePath("bridge.sock"))) return 2;

    qmlRegisterType<TestBroker>("net.asivery.XoviMessageBroker", 2, 0, "XoviMessageBroker");
    QQmlEngine engine;
    QQmlComponent view(&engine);
    view.setData(R"QML(import QtQuick
import "."
Window {
    id: win
    visible: true; width: 220; height: 160
    property bool panelOpen: true
    property bool stuck: false
    property int closeDelay: 0
    property var bridge: host.link
    signal reported(string text)
    QtObject { id: layout; function contains(key) { return win.panelOpen } }
    QtObject { id: nav; function close(key) {
        if (win.stuck) return
        if (win.closeDelay) later.restart()
        else win.panelOpen = false
    } }
    Timer { id: later; interval: win.closeDelay; onTriggered: win.panelOpen = false }
    QtObject { id: notices; function enqueue(message) { win.reported(message.text) } }
    Rectangle { anchors.fill: parent; color: win.panelOpen ? "black" : "red" }
    Host { id: host; navigator: nav; layoutModel: layout; notifications: notices }
    ScreenRequest { id: tile }
    function tap() { tile.request() }
})QML", QUrl::fromLocalFile(QDir(argv[1]).absoluteFilePath("TestWindow.qml")));
    std::unique_ptr<QObject> window(view.create());
    auto *quick = qobject_cast<QQuickWindow *>(window.get());
    if (!quick) { qWarning().noquote() << view.errorString(); return 3; }
    auto *link = quick->property("bridge").value<QObject *>();
    if (!link) return 3;
    int frames = 0;
    QObject::connect(quick, &QQuickWindow::frameSwapped, quick, [&] {
        present(quick->property("panelOpen").toBool());
        ++frames;
    });
    if (!QTest::qWaitFor([&] { return link->property("paired").toBool() && frames > 0; })) return 4;

    QSignalSpy notices(quick, SIGNAL(reported(QString)));
    auto notice = [&](const QString &text) {
        return QTest::qWaitFor([&] { return !notices.isEmpty() && notices.last().at(0).toString() == text; }, 4500);
    };
    auto tap = [&] { return QMetaObject::invokeMethod(quick, "tap"); };
    auto saved = [&] { return QDir(pictures).entryList({"*-pc-*.png"}, QDir::Files); };
    auto diskMatches = [&](const QByteArray &bytes) {
        for (const auto &name : saved()) {
            QFile file(QDir(pictures).filePath(name));
            if (file.open(QIODevice::ReadOnly) && file.readAll() == bytes) return true;
        }
        return false;
    };
    auto reopen = [&] {
        const int previous = frames;
        quick->setProperty("panelOpen", true);
        return QTest::qWaitFor([&] { return frames > previous; });
    };

    QElapsedTimer elapsed;
    elapsed.start();
    if (!tap() || !tap() || !notice("Screenshot saved and copied to PC") || transferred.size() != 1 ||
        saved().size() != 1 || TestBroker::requests != 0 || !diskMatches(transferred.first())) return 5;
    const auto ms = elapsed.elapsed();
    const auto fast = QImage::fromData(transferred.first());
    if (fast.size() != QSize(1404,1872) || fast.pixelColor(0,0) != QColor(Qt::red) ||
        fast.pixelColor(1403,1871) != QColor(Qt::red)) return 6;
    std::printf("Real Qt window, duplicate tap, saved PNG and receipt: %lld ms\n", (long long)ms);

    if (!reopen()) return 7;
    setReload(true); // Unknown provider layout must go through rm-shot.
    notices.clear();
    quick->setProperty("closeDelay", 100);
    if (!tap() || !notice("Screenshot saved and copied to PC") || transferred.size() != 2 ||
        TestBroker::requests != 1 || !diskMatches(transferred.last())) return 8;
    if (QImage::fromData(transferred.last()).pixelColor(0,0) != QColor(Qt::blue)) return 8;

    if (!reopen()) return 9;
    setReload(false);
    notices.clear();
    sendState(client, true);
    if (!QTest::qWaitFor([&] { return link->property("paused").toBool(); }) ||
        !tap() || !notice("Screenshot saved on tablet") || saved().size() != 3 || transferred.size() != 2) return 10;

    if (!reopen()) return 11;
    quick->setProperty("stuck", true);
    if (!tap() || !notice("Close Quick Settings to take a screenshot") || saved().size() != 3) return 12;
    std::puts("Delayed close, broker completion, paused local save and stuck-panel checks passed");
    return 0;
}
#include "screenshot-ui.moc"
