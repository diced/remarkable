#include "status.h"
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QNetworkProxy>
#include <algorithm>
#include <utility>

namespace {
constexpr qsizetype maxStatus = 4 * 1024 * 1024;
constexpr int requestTimeoutMs = 4500;

QString address(const QJsonArray &ips) {
    for (const auto &ip : ips) {
        const QString value = ip.toString();
        if (!value.isEmpty() && !value.contains(':')) return value;
    }
    return ips.isEmpty() ? QString() : ips.first().toString();
}

QVariantMap summarize(const QJsonObject &data, bool detailed) {
    QString state = data.value("BackendState").toString();
    if (state.isEmpty()) return {{"state", "Invalid"}};
    const auto self = data.value("Self").toObject();
    const bool running = state == "Running";
    if (running && self.value("Online").isBool() && !self.value("Online").toBool()) state = "Offline";
    auto ip = address(data.value("TailscaleIPs").toArray());
    if (ip.isEmpty()) ip = address(self.value("TailscaleIPs").toArray());
    QVariantMap result{{"state", state}, {"canStart", state == "Stopped"},
                       {"canStop", running || state == "Starting"}, {"ip", ip},
                       {"name", self.value("HostName").toString()},
                       {"network", data.value("CurrentTailnet").toObject().value("Name").toString()},
                       {"detailed", detailed}};
    const auto health = data.value("Health").toArray();
    if (!health.isEmpty()) result["health"] = health.first().toString().simplified().left(300);
    // The detail view only presents peers while connected.
    if (!detailed || state != "Running") return result;
    QVariantList online, offline;
    const auto peers = data.value("Peer").toObject();
    for (auto it = peers.begin(); it != peers.end(); ++it) {
        const auto peer = it.value().toObject();
        QString name = peer.value("HostName").toString();
        if (name.isEmpty()) name = peer.value("DNSName").toString().section('.', 0, 0);
        const auto peerIP = address(peer.value("TailscaleIPs").toArray());
        if (name.isEmpty() && peerIP.isEmpty()) continue;
        const bool up = peer.value("Online").toBool();
        const bool active = up && peer.value("Active").toBool();
        QString path;
        if (active) {
            if (!peer.value("CurAddr").toString().isEmpty()) path = "direct";
            else if (!peer.value("PeerRelay").toString().isEmpty()) path = "peer-relay";
            else if (!peer.value("Relay").toString().isEmpty()) path = "relay";
        }
        QVariantMap row{{"name", name.isEmpty() ? peerIP : name}, {"ip", peerIP},
                        {"online", up}, {"active", active}, {"path", path}};
        (up ? online : offline).append(row);
    }
    const auto byName = [](const QVariant &a, const QVariant &b) {
        const auto l = a.toMap(), r = b.toMap();
        if (l.value("active") != r.value("active")) return l.value("active").toBool();
        const int order = QString::compare(l.value("name").toString(), r.value("name").toString(), Qt::CaseInsensitive);
        return order ? order < 0 : l.value("ip").toString() < r.value("ip").toString();
    };
    std::sort(online.begin(), online.end(), byName);
    std::sort(offline.begin(), offline.end(), byName);
    result.insert("online", online);
    result.insert("offline", offline);
    return result;
}
}

TailnetStatus::TailnetStatus(QObject *parent)
    : TailnetStatus(QStringLiteral("/run/tailscale/tailscaled.sock"), parent) {}

TailnetStatus::TailnetStatus(QString path, QObject *parent)
    : QObject(parent), socket(std::move(path)), snapshot{{"state", "Loading"}} {
    network.setProxy(QNetworkProxy::NoProxy);
    poll.setSingleShot(true);
    connect(&poll, &QTimer::timeout, this, &TailnetStatus::refresh);
    // Qt's transfer timeout resets on progress. Bound the whole request
    // as well, including a PATCH whose response never finishes.
    deadline.setSingleShot(true);
    connect(&deadline, &QTimer::timeout, this, [this] {
        if (pending) pending->abort();
    });
}

TailnetStatus::~TailnetStatus() {
    if (pending) {
        disconnect(pending, nullptr, this, nullptr);
        pending->abort();
    }
}

void TailnetStatus::setStatus(QVariantMap value) {
    if (snapshot == value) return;
    snapshot = std::move(value);
    emit statusChanged();
}

void TailnetStatus::setMessage(const QString &value) {
    if (message == value) return;
    message = value;
    emit actionErrorChanged();
}

void TailnetStatus::setChangePhase(ChangePhase phase) {
    const bool wasChanging = changing();
    changePhase = phase;
    if (wasChanging != changing()) emit changingChanged();
}

void TailnetStatus::cancelRead() {
    poll.stop();
    if (!pending || changePhase == ChangePhase::Writing) return;
    deadline.stop();
    disconnect(pending, nullptr, this, nullptr);
    pending->abort();
    pending->deleteLater();
    pending = nullptr;
}

void TailnetStatus::setObserving(bool on) {
    if (watching == on) return;
    watching = on;
    cancelRead();
    if (on) refresh();
    else {
        if (changePhase == ChangePhase::Confirming) setChangePhase(ChangePhase::Idle);
        setStatus({{"state", "Loading"}});
        setMessage({});
    }
    emit observingChanged();
}

void TailnetStatus::setDetails(bool on) {
    if (expanded == on) return;
    expanded = on;
    cancelRead();
    if (!on) {
        setMessage({});
        if (snapshot.value("detailed").toBool()) {
            auto summary = snapshot;
            summary.remove("online");
            summary.remove("offline");
            summary["detailed"] = false;
            setStatus(std::move(summary));
        }
    }
    refresh();
    emit detailsChanged();
}

void TailnetStatus::refresh() {
    if (watching && !pending && changePhase != ChangePhase::Writing) request(false);
}

void TailnetStatus::setConnected(bool on) {
    if (!watching || !expanded || changing() || !snapshot.value(on ? "canStart" : "canStop").toBool()) return;
    cancelRead();
    setMessage({});
    setChangePhase(ChangePhase::Writing);
    request(true, on);
}

void TailnetStatus::schedule() {
    if (!watching || pending) return;
    // The collapsed row requests no peer list. Neither timer runs outside Quick Settings.
    poll.start(snapshot.value("state") == "Starting" ? 1500 : expanded ? 5000 : 10000);
}

void TailnetStatus::request(bool write, bool on) {
    poll.stop();
    const bool detailed = expanded;
    const auto resource = write ? "prefs" : detailed ? "status" : "status?peers=false";
    QNetworkRequest req(QUrl(QStringLiteral("unix+http://local-tailscaled.sock/localapi/v0/") + resource));
#if QT_VERSION >= QT_VERSION_CHECK(6, 8, 0)
    constexpr auto socketPath = QNetworkRequest::FullLocalServerNameAttribute;
#else
    // The ARM build headers are Qt 6.4. The verified 6.10.3 runtime supplies this public Qt 6.8 attribute.
    constexpr auto socketPath = static_cast<QNetworkRequest::Attribute>(29);
#endif
    req.setAttribute(socketPath, socket);
    req.setAttribute(QNetworkRequest::RedirectPolicyAttribute, QNetworkRequest::ManualRedirectPolicy);
    req.setTransferTimeout(requestTimeoutMs);
    if (write) {
        req.setHeader(QNetworkRequest::ContentTypeHeader, QStringLiteral("application/json"));
        const QJsonObject prefs{{"WantRunningSet", true}, {"WantRunning", on}};
        pending = network.sendCustomRequest(req, "PATCH", QJsonDocument(prefs).toJson(QJsonDocument::Compact));
    } else {
        pending = network.get(req);
    }
    auto *reply = pending;
    deadline.start(requestTimeoutMs);
    // Leave room for one excess byte so an oversized status cannot stall at the limit.
    reply->setReadBufferSize(write ? 64 * 1024 : maxStatus + 1);
    connect(reply, &QIODevice::readyRead, this, [reply, write] {
        if (write) reply->skip(reply->bytesAvailable());
        else if (reply->bytesAvailable() > maxStatus) reply->abort();
    });
    connect(reply, &QNetworkReply::finished, this, [this, reply, write, detailed] {
        deadline.stop();
        const int code = reply->attribute(QNetworkRequest::HttpStatusCodeAttribute).toInt();
        const bool ok = reply->error() == QNetworkReply::NoError && code == 200;
        pending = nullptr;
        reply->deleteLater();
        if (write) {
            setChangePhase(ok && watching ? ChangePhase::Confirming : ChangePhase::Idle);
            if (!ok && watching && expanded) {
                // A timeout can follow a successful change. Refresh to learn the actual state.
                setMessage(code == 401 || code == 403 ? tr("Tailscale denied this change.")
                                                       : tr("Couldn’t confirm the connection change."));
            }
            refresh();
            return;
        }
        if (ok && reply->bytesAvailable() <= maxStatus) {
            setStatus(summarize(QJsonDocument::fromJson(reply->readAll()).object(), detailed));
        } else {
            setStatus({{"state", code == 403 || code == 401 ? "Denied" : "Unavailable"}});
        }
        if (changePhase == ChangePhase::Confirming) setChangePhase(ChangePhase::Idle);
        schedule();
    });
}
