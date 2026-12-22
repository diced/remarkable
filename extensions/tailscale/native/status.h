#pragma once
#include <QObject>
#include <QNetworkAccessManager>
#include <QNetworkReply>
#include <QTimer>
#include <QVariantMap>

class TailnetStatus : public QObject {
    Q_OBJECT
    Q_PROPERTY(bool observing READ observing WRITE setObserving NOTIFY observingChanged)
    Q_PROPERTY(bool details READ details WRITE setDetails NOTIFY detailsChanged)
    Q_PROPERTY(QVariantMap status READ status NOTIFY statusChanged)
    Q_PROPERTY(bool changing READ changing NOTIFY changingChanged)
    Q_PROPERTY(QString actionError READ actionError NOTIFY actionErrorChanged)
public:
    explicit TailnetStatus(QObject *parent = nullptr);
    TailnetStatus(QString socketPath, QObject *parent);
    ~TailnetStatus() override;
    bool observing() const { return watching; }
    bool details() const { return expanded; }
    bool changing() const { return changePhase != ChangePhase::Idle; }
    QVariantMap status() const { return snapshot; }
    QString actionError() const { return message; }
    void setObserving(bool on);
    void setDetails(bool on);
    Q_INVOKABLE void refresh();
    Q_INVOKABLE void setConnected(bool on);
signals:
    void observingChanged();
    void detailsChanged();
    void statusChanged();
    void changingChanged();
    void actionErrorChanged();
private:
    enum class ChangePhase { Idle, Writing, Confirming };
    void setChangePhase(ChangePhase phase);
    void request(bool write, bool on = false);
    void cancelRead();
    void setStatus(QVariantMap value);
    void setMessage(const QString &value);
    void schedule();
    QNetworkAccessManager network;
    QNetworkReply *pending = nullptr;
    QTimer poll, deadline;
    const QString socket;
    QVariantMap snapshot;
    QString message;
    ChangePhase changePhase = ChangePhase::Idle;
    bool watching = false;
    bool expanded = false;
};
