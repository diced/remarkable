// An isolated offscreen Qt process. Exercises the same plugin and Qt Quick controls as xochitl.
#include <QClipboard>
#include <QEventLoop>
#include <QSignalBlocker>
#include <QSocketNotifier>
#include <unistd.h>
#include <QGuiApplication>
#include <QImage>
#include <QQmlComponent>
#include <QQmlEngine>
#include <QFileInfo>
#include <QPointF>
#include <QUrl>
#include <QTimer>
#include <QTextStream>
#include <memory>

class TestScene : public QObject {
    Q_OBJECT
public:
    QImage received;
    QPointF receivedAt;
    QString sourcePath;
    Q_INVOKABLE void insertImageFileAsSceneItem(const QUrl &source, const QPointF &position) {
        sourcePath = source.toLocalFile();
        received.load(sourcePath, "PNG");
        receivedAt = position;
    }
};

static bool swatchMatches(QObject *view, bool transparent) {
    QEventLoop rendered;
    QObject::connect(view, SIGNAL(sampled()), &rendered, SLOT(quit()));
    QTimer::singleShot(50, view, [view] { QMetaObject::invokeMethod(view, "sample"); });
    QTimer::singleShot(3000, &rendered, &QEventLoop::quit);
    rendered.exec();

    const auto image = view->property("pixels").value<QImage>();
    const auto swatch = view->property("swatch").toRect();
    const auto label = view->property("labelBounds").toRect();
    if (image.isNull() || !view->property("singleSlot").toBool() ||
        view->property("caption").toString() != (transparent ? "Clear" : "White") ||
        !image.rect().contains(swatch) || !image.rect().contains(label) || label.top() <= swatch.bottom()) return false;
    auto ink = [&](int x, int y) { return qGray(image.pixel(x, y)) < 128; };
    if (!ink(swatch.left() + 1, swatch.center().y())) return false;
    for (int row = 0; row < 4; ++row) {
        for (int col = 0; col < 4; ++col) {
            const int x = swatch.left() + 2 + col * 7 + 3;
            const int y = swatch.top() + 2 + row * 7 + 3;
            if (ink(x, y) != (transparent && (row + col) % 2 == 0)) return false;
        }
    }
    for (int y = label.top(); y <= label.bottom(); ++y)
        for (int x = label.left(); x <= label.right(); ++x)
            if (ink(x, y)) return true;
    return false;
}

int main(int argc,char **argv) {
    QGuiApplication app(argc,argv);
    const bool enroll = argc == 3 && QByteArray(argv[2]) == "--enroll";
    if (argc != 2 && !enroll) return 2;
    if (enroll) {
        const QString directory = QFileInfo(argv[1]).absolutePath();
        if (!directory.startsWith("/home/root/.local/share/.rmuc-test.") ||
            qEnvironmentVariable("RMUC_GUI_SOCKET") != directory + "/run/ui") return 2;
    }
    QQmlEngine engine;
    const auto origin=QUrl::fromLocalFile(QFileInfo(argv[1]).absoluteFilePath());
    QQmlComponent comp(&engine);
    comp.setData(R"QML(import QtQuick
import "native" 1.0 as Native
TextInput {
    property var link: Native.Link
    property int confirmations: 0
    property int captureFailures: 0
    Connections {
        target: Native.Link
        function onNotice(message) {
            if (message === "Copied to PC") confirmations++
            if (message === "Couldn’t send this capture") captureFailures++
        }
    }
    function pasteMatches() { paste(); return text === "rmuc-Qt-✓" }
    function localCopy() { text = "rmuc-field-return"; selectAll(); copy() }
})QML",origin);
    std::unique_ptr<QObject> field(comp.create());
    if (!field) { QTextStream(stderr)<<comp.errorString(); return 3; }
    QObject *link=field->property("link").value<QObject *>();
    if (!link) return 4;
    // Load external QML with the tablet's own installed controls.
    for (const char *name: {"Host.qml","Settings.qml","NotebookEdge.qml"}) {
        QQmlComponent check(&engine,origin.resolved(QUrl(name)));
        std::unique_ptr<QObject> item(check.create());
        if (!item) { QTextStream(stderr)<<check.errorString(); return 5; }
    }
    QQmlComponent buttons(&engine,origin.resolved(QUrl("SelectionButtons.qml")));
    std::unique_ptr<QObject> panel(buttons.create());
    if (!panel) { QTextStream(stderr)<<buttons.errorString(); return 5; }
    QObject *toggle = panel->findChild<QObject *>("rmucBackground");
    if (!toggle) return 5;
    TestScene scene;
    // A native capture is sourced exclusively from the notebook's scene clipboard.
    // The test scene is deliberately a different QObject with an image of its own.
    auto rejectedCapture = [&](QObject *source, bool manual) {
        bool sent = true;
        return QMetaObject::invokeMethod(link, "sendCapture", Q_RETURN_ARG(bool, sent),
                                         Q_ARG(QObject *, source), Q_ARG(bool, manual)) && !sent;
    };
    // Only the isolated fixture opts into driving the tablet-side pairing buttons.
    // The driver reads the displayed code and returns the independently obtained desktop code.
    QByteArray answer;
    QString displayedCode;
    bool opened = false;
    QSocketNotifier approval(STDIN_FILENO, QSocketNotifier::Read);
    approval.setEnabled(false);
    QObject::connect(&approval, &QSocketNotifier::activated, [&] {
        char chunk[16];
        const auto count = ::read(STDIN_FILENO, chunk, sizeof chunk);
        if (count <= 0) { app.exit(13); return; }
        answer.append(chunk, count);
        if (answer.size() < 9 && !answer.contains('\n')) return;
        bool ok = false;
        if (answer != displayedCode.toLatin1() + '\n' ||
            !QMetaObject::invokeMethod(link, "approvePairing", Q_RETURN_ARG(bool, ok),
                                       Q_ARG(QString, displayedCode)) || !ok) {
            app.exit(13); return;
        }
        approval.setEnabled(false);
    });
    QTimer poll; int step=0;
    QObject::connect(&poll,&QTimer::timeout,[&] {
        if (!link->property("connected").toBool()) return;
        if (!step) {
            puts("READY"); fflush(stdout); step=1;
            bool ok = false;
            if (enroll && (!QMetaObject::invokeMethod(link, "openPairing", Q_RETURN_ARG(bool, ok)) || !ok)) {
                app.exit(13); return;
            }
        }
        if (enroll && link->property("pairingOpen").toBool()) {
            if (!opened) { puts("PAIRING_OPEN"); fflush(stdout); opened = true; }
            const QString code = link->property("pairingCode").toString();
            if (displayedCode.isEmpty() && code.size() == 8) {
                displayedCode = code;
                printf("VERIFY %s\n", code.toLatin1().constData()); fflush(stdout);
                approval.setEnabled(true);
            }
        }
        if (step==1 && link->property("kind").toString()=="text") {
            QVariant ok;
            if (!QMetaObject::invokeMethod(field.get(),"pasteMatches",Q_RETURN_ARG(QVariant,ok)) || !ok.toBool()) {app.exit(6);return;}
            puts("TEXT_OK");fflush(stdout);step=2;
            QMetaObject::invokeMethod(field.get(),"localCopy");
        }
        if (step==2 && link->property("kind").toString()=="png") {
            QSignalBlocker sampling(poll);
            if (!swatchMatches(panel.get(), false)) {qWarning("White swatch or caption did not render in one slot");app.exit(10);return;}
            bool ok=false;
            const QPointF position(37.5, 112);
            QMetaObject::invokeMethod(link, "pasteImage", Q_RETURN_ARG(bool,ok),
                                      Q_ARG(QObject*,&scene), Q_ARG(QPointF,position));
            if (!ok || scene.receivedAt != position || scene.sourcePath.isEmpty() || QFileInfo::exists(scene.sourcePath) ||
                scene.received.size()!=QSize(3,2) || scene.received.pixelColor(0,0)!=QColor(Qt::red)) {app.exit(7);return;}
            // Both QClipboard and the scene contain an image here. Neither may be
            // exported by an invalid Capture request. Only manual failures notify.
            if (!rejectedCapture(&scene, false) || !rejectedCapture(&scene, true) ||
                !rejectedCapture(nullptr, true) || field->property("captureFailures").toInt() != 2) {
                app.exit(12); return;
            }
            QImage selection(2,3,QImage::Format_ARGB32);selection.fill(Qt::transparent);selection.setPixelColor(1,1,Qt::blue);
            QMetaObject::invokeMethod(link,"sendSelection",Q_RETURN_ARG(bool,ok),Q_ARG(QImage,selection),Q_ARG(bool,true));
            if (!ok) {app.exit(8);return;}
            puts("IMAGE_OK");fflush(stdout);step=3;
        }
        if (step==3 && field->property("confirmations").toInt()==1) {
            puts("ACK_OK");fflush(stdout);step=4;
            QMetaObject::invokeMethod(toggle,"clicked");
        }
        if (step==4 && !link->property("whiteBackground").toBool()) {
            QSignalBlocker sampling(poll);
            if (!swatchMatches(panel.get(), true)) {qWarning("Checkerboard or caption did not render in one slot");app.exit(11);return;}
            bool ok=false;
            QImage selection(2,3,QImage::Format_ARGB32);
            selection.fill(Qt::transparent);selection.setPixelColor(1,1,Qt::blue);
            QMetaObject::invokeMethod(link,"sendSelection",Q_RETURN_ARG(bool,ok),Q_ARG(QImage,selection),Q_ARG(bool,true));
            if (!ok) {app.exit(8);return;}
            step=5;
        }
        if (step==5 && field->property("confirmations").toInt()==2) {
            QMetaObject::invokeMethod(link,"setPolicy",Q_ARG(bool,false),Q_ARG(bool,true),Q_ARG(int,120)); step=6;
        }
        if (step==6 && link->property("paused").toBool()) {
            if (!rejectedCapture(&scene, true) || !rejectedCapture(&scene, false)) {app.exit(12);return;}
            puts("PAUSE_OK");fflush(stdout);app.exit(0);
        }
    });
    puts("WAITING"); fflush(stdout);
    poll.start(50);
    QTimer::singleShot(90000,&app,[&]{app.exit(9);});
    return app.exec();
}
#include "qtprobe.moc"
