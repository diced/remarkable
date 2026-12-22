#include "status.h"
#include <QElapsedTimer>
#include <QGuiApplication>
#include <QJsonDocument>
#include <QJsonArray>
#include <QJsonObject>
#include <QLocalServer>
#include <QLocalSocket>
#include <QQmlComponent>
#include <QQmlEngine>
#include <QTemporaryDir>
#include <QThread>
#include <QTimer>
#include <cstdio>
#include <functional>
#include <memory>

static bool waitUntil(const std::function<bool()> &condition, int timeout = 6000) {
    QElapsedTimer time;
    time.start();
    while (!condition() && time.elapsed() < timeout) {
        QCoreApplication::processEvents(QEventLoop::AllEvents, 20);
        QThread::msleep(5);
    }
    return condition();
}

class LocalFixture {
public:
    QLocalServer server;
    bool running = true, deny = false, malformed = false, valid = true, dripNext = false;
    int summary = 0, details = 0, writes = 0;
    LocalFixture() {
        QObject::connect(&server, &QLocalServer::newConnection, &server, [this] {
            auto *socket = server.nextPendingConnection();
            QObject::connect(socket, &QLocalSocket::disconnected, socket, &QObject::deleteLater);
            auto input = std::make_shared<QByteArray>();
            auto receive = [this, socket, input] {
                input->append(socket->readAll());
                const int split = input->indexOf("\r\n\r\n");
                if (split < 0) return;
                const auto header = input->left(split).toLower();
                int length = 0;
                for (auto line : header.split('\n'))
                    if (line.startsWith("content-length:")) length = line.mid(15).trimmed().toInt();
                if (input->size() < split + 4 + length) return;
                valid &= header.contains("\nhost: local-tailscaled.sock");
                const auto method = header.left(header.indexOf(" http/"));
                QByteArray response;
                int code = 200;
                if (method == "patch /localapi/v0/prefs") {
                    ++writes;
                    const auto prefs = QJsonDocument::fromJson(input->mid(split+4, length)).object();
                    valid &= prefs.size() == 2 && prefs.value("WantRunningSet").toBool() && prefs.value("WantRunning").isBool();
                    if (deny) code = 403;
                    else running = prefs.value("WantRunning").toBool();
                    response = "{}";
                } else {
                    const bool full = method == "get /localapi/v0/status";
                    valid &= full || method == "get /localapi/v0/status?peers=false";
                    if (full) ++details; else ++summary;
                    QJsonObject result{{"BackendState", running ? "Running" : "Stopped"},
                        {"Self", QJsonObject{{"HostName", "Tablet"}, {"Online", running}}},
                        {"TailscaleIPs", QJsonArray{"fd00::1", "100.64.0.1"}},
                        {"CurrentTailnet", QJsonObject{{"Name","example.test"}}}};
                    if (full) result["Peer"] = QJsonDocument::fromJson(R"({"x":{"HostName":"Mac","TailscaleIPs":["fd00::2","100.64.0.2"],"Online":true,"Active":true,"CurAddr":"1.2.3.4:5","Relay":"lax"},"y":{"HostName":"Desk","Online":true},"z":{"DNSName":"phone.example.","Online":false}})").object();
                    response = malformed ? QByteArray("bad json") : QJsonDocument(result).toJson(QJsonDocument::Compact);
                }
                if (dripNext) {
                    // Keep the connection active without completing the response.
                    dripNext = false;
                    socket->write("HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2048\r\n\r\n ");
                    auto *drip = new QTimer(socket);
                    QObject::connect(drip, &QTimer::timeout, socket, [socket] { socket->write(" ", 1); });
                    QObject::connect(socket, &QLocalSocket::disconnected, drip, &QTimer::stop);
                    drip->start(250);
                    return;
                }
                socket->write("HTTP/1.1 " + QByteArray::number(code) + (code == 200 ? " OK" : " Forbidden") +
                    "\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: " +
                    QByteArray::number(response.size()) + "\r\n\r\n" + response);
                socket->disconnectFromServer();
            };
            QObject::connect(socket, &QLocalSocket::readyRead, socket, receive);
            receive();
        });
    }
};

#define CHECK(expr) do { if (!(expr)) { std::fprintf(stderr, "Failed at line %d: %s\n", __LINE__, #expr); return 1; } } while (false)

int main(int argc, char **argv) {
    QGuiApplication app(argc, argv);
    if (argc != 2 && argc != 3) return 2;
    QQmlEngine engine;
    // The firmware registers Ark and QuickSettingsToggle inside xochitl. The live
    // screen test covers those controls. This standalone engine checks the same plugin.
    QQmlComponent component(&engine);
    component.setData("import QtQuick\nimport \"native\" 1.0 as Native\nNative.TailnetStatus {}",
                      QUrl::fromLocalFile(QString::fromLocal8Bit(argv[1]) + "/Probe.qml"));
    std::unique_ptr<QObject> registered(component.create());
    if (!registered) { qWarning().noquote() << component.errorString(); return 3; }
    CHECK(!registered->property("observing").toBool());
    if (argc == 3 && QByteArray(argv[2]) == "--live") {
        TailnetStatus link;
        link.setDetails(true);
        link.setObserving(true);
        CHECK(waitUntil([&]{ return link.status()["state"] != "Loading"; }));
        const auto s = link.status();
        CHECK(s.value("detailed").toBool());
        std::printf("Live Tailscale status: %s, %lld online, %lld offline.\n", qPrintable(s["state"].toString()),
            (long long)s["online"].toList().size(), (long long)s["offline"].toList().size());
        return 0;
    }
    QTemporaryDir temp;
    LocalFixture fixture;
    CHECK(temp.isValid() && fixture.server.listen(temp.filePath("tailscaled.sock")));
    TailnetStatus link(fixture.server.fullServerName(), nullptr);
    link.refresh();
    CHECK(fixture.summary == 0);
    link.setObserving(true);
    CHECK(waitUntil([&]{ return link.status()["state"] == "Running"; }));
    CHECK(fixture.summary == 1 && fixture.details == 0 && link.status()["ip"] == "100.64.0.1");
    link.setDetails(true);
    CHECK(waitUntil([&]{ return link.status()["detailed"].toBool(); }));
    const auto s = link.status();
    const auto online = s.value("online").toList();
    CHECK(online.size() == 2 && online.first().toMap()["name"] == "Mac" && online.first().toMap()["path"] == "direct");
    CHECK(online.first().toMap()["ip"] == "100.64.0.2");
    CHECK(s["offline"].toList().size() == 1);
    fixture.deny = true;
    link.setConnected(false);
    CHECK(waitUntil([&]{ return !link.changing() && !link.actionError().isEmpty(); }));
    CHECK(fixture.running);
    link.setDetails(false);
    CHECK(link.actionError().isEmpty() && link.status()["state"] == "Running");
    CHECK(!link.status()["detailed"].toBool() && !link.status().contains("online") && !link.status().contains("offline"));
    link.setDetails(true);
    CHECK(!link.status()["detailed"].toBool());
    CHECK(waitUntil([&]{ return link.status()["detailed"].toBool(); }));
    fixture.deny = false;
    link.setConnected(false);
    link.setConnected(false);
    CHECK(waitUntil([&]{ return link.status()["state"] == "Stopped"; }));
    link.setConnected(true);
    CHECK(waitUntil([&]{ return link.status()["state"] == "Running"; }));
    CHECK(fixture.writes == 3 && fixture.valid);
    fixture.dripNext = true;
    link.refresh();
    CHECK(waitUntil([&]{ return link.status()["state"] == "Unavailable"; }, 6500));
    link.refresh();
    CHECK(waitUntil([&]{ return link.status()["state"] == "Running"; }));
    fixture.dripNext = true;
    link.setConnected(false);
    CHECK(waitUntil([&]{ return !link.changing() && !link.actionError().isEmpty()
                              && link.status()["state"] == "Stopped"; }, 6500));
    CHECK(fixture.writes == 4 && fixture.valid);
    link.setConnected(true);
    CHECK(waitUntil([&]{ return link.status()["state"] == "Running"; }));
    fixture.malformed = true;
    link.refresh();
    CHECK(waitUntil([&]{ return link.status()["state"] == "Invalid"; }));
    CHECK(!link.status().contains("online"));
    link.setObserving(false);
    const int calls = fixture.summary + fixture.details;
    link.refresh();
    CHECK(link.status()["state"] == "Loading");
    CHECK(!waitUntil([&]{ return fixture.summary + fixture.details != calls; }, 5600));
    fixture.malformed = false;
    link.setObserving(true);
    CHECK(waitUntil([&]{ return link.status()["detailed"].toBool(); }));
    std::puts("PASS: QML plugin, local socket, summary, peer status, masked connect/disconnect, error recovery and no hidden polling.");
    return 0;
}
