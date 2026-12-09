#pragma once
#include <QObject>
#include <QByteArray>
#include <QImage>
#include <QJsonObject>
#include <QPointF>
#include <QLocalSocket>
#include <QTimer>
#include <QThreadPool>
#include <QTemporaryDir>
#include <memory>

class Link final : public QObject {
    Q_OBJECT
    Q_PROPERTY(bool connected READ connected NOTIFY stateChanged)
    Q_PROPERTY(bool macOnline READ macOnline NOTIFY stateChanged)
    Q_PROPERTY(bool paired READ paired NOTIFY stateChanged)
    Q_PROPERTY(bool pairingOpen READ pairingOpen NOTIFY stateChanged)
    Q_PROPERTY(bool pairingApproved READ pairingApproved NOTIFY stateChanged)
    Q_PROPERTY(QString pairingCode READ pairingCode NOTIFY stateChanged)
    Q_PROPERTY(QString pairingAddress READ pairingAddress NOTIFY stateChanged)
    Q_PROPERTY(bool whiteBackground READ whiteBackground NOTIFY stateChanged)
    Q_PROPERTY(bool automatic READ automatic NOTIFY stateChanged)
    Q_PROPERTY(bool paused READ paused NOTIFY stateChanged)
    Q_PROPERTY(int ttl READ ttl NOTIFY stateChanged)
    Q_PROPERTY(QString kind READ kind NOTIFY incomingChanged)
    Q_PROPERTY(QString incomingID READ incomingID NOTIFY incomingChanged)
    Q_PROPERTY(QString incomingText READ incomingText NOTIFY incomingChanged)
public:
    explicit Link(QObject *parent = nullptr);
    ~Link() override;
    bool connected() const { return ready; }
    bool macOnline() const { return online; }
    bool paired() const { return hasPeer; }
    bool pairingOpen() const { return enrollmentOpen; }
    bool pairingApproved() const { return enrollmentApproved; }
    QString pairingCode() const { return enrollmentCode; }
    QString pairingAddress() const { return enrollmentAddress; }
    Q_INVOKABLE bool openPairing();
    Q_INVOKABLE bool approvePairing(const QString &displayedCode);
    Q_INVOKABLE void cancelPairing();
    Q_INVOKABLE bool forgetPeer();
    bool whiteBackground() const { return !transparentSelection; }
    Q_INVOKABLE void toggleSelectionBackground();
    bool automatic() const { return autoSync; }
    bool paused() const { return suspended; }
    int ttl() const { return seconds; }
    QString kind() const;
    QString incomingID() const;
    QString incomingText() const;
    Q_INVOKABLE bool pasteImage(QObject *controller, const QPointF &position);
    Q_INVOKABLE bool sendSelection(const QImage &image, bool manual);
    Q_INVOKABLE bool sendCapture(QObject *notebook, bool manual);
    Q_INVOKABLE void attachHost();
    static void requestAtHost();
    Q_INVOKABLE QString prepareScreenshot();
    Q_INVOKABLE bool startFastScreenshot();
    Q_INVOKABLE void screenshotCompleted(const QString &path);
    Q_INVOKABLE void cancelScreenshot();
    Q_INVOKABLE void observeNotebookText(const QString &value);
    Q_INVOKABLE bool sendCurrent(bool manual);
    Q_INVOKABLE void setPolicy(bool automatic, bool paused, int ttl);
    Q_INVOKABLE bool safeFocus() const;
signals:
    void notice(const QString &message);
    void screenshotRequested();
    void stateChanged();
    void incomingChanged();
    void writeNotebookText(const QString &value);
    void clearNotebookText(const QString &value);
private:
    void report(const QString &message);
    void collectScreenshot();
    void awaitingConfirmation(bool screenshot);
    bool sendImage(const QImage &image, bool manual);
    void connectLocal();
    void scheduleReconnect();
    void readMessages();
    void apply(const QJsonObject &object);
    void forget();
    bool canSend(bool manual) const;
    bool sendData(const QString &kind, const QByteArray &data, bool manual);
    bool write(const QJsonObject &fields, const QByteArray &payload = {});
    QLocalSocket socket;
    QTimer reconnect, expiry, confirmation, screenshotPoll;
    std::unique_ptr<QTemporaryDir> captureDirectory;
    QThreadPool captureWorker;
    QString lastSentID, pendingID;
    qint64 captureDeadline = 0, pendingUntil = 0;
    bool pendingScreenshot = false;
    bool enrollmentOpen = false, enrollmentApproved = false;
    QString enrollmentCode, enrollmentAddress;
    bool transparentSelection = false;
    bool backgroundChangeRequested = false;
    QByteArray buffer, lastHash;
    qint64 lastUntil = 0, deadline = 0;
    QString currentID, currentKind, value;
    QByteArray incomingPng;
    bool ready = false, online = false, hasPeer = false, autoSync = false, suspended = false, applying = false;
    int seconds = 120;
    int retryDelayMs = 500;
};
