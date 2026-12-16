//! Direct TLS 1.3 to the tablet. Discovery is only a routing hint.
use super::store::{self, Peer};
use anyhow::{Result, bail, ensure};
use mdns_sd::{ServiceDaemon, ServiceEvent};
use sha2::{Digest, Sha256};
use socket2::{SockRef, TcpKeepalive};
use std::{
    net::{IpAddr, SocketAddr},
    path::Path,
    sync::Arc,
    time::Duration,
};
use tokio::{
    io::{AsyncBufRead, AsyncBufReadExt, AsyncReadExt, AsyncWrite, AsyncWriteExt, BufReader},
    net::{TcpStream, lookup_host},
    time::timeout,
};
use tokio_rustls::{
    TlsConnector,
    client::TlsStream,
    rustls::{
        self, ClientConfig, DigitallySignedStruct, Error, SignatureScheme,
        client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier},
        crypto::{CryptoProvider, verify_tls13_signature},
        pki_types::{CertificateDer, ServerName, UnixTime},
    },
};

const PORT: u16 = 48723;
const ALPN: &[u8] = b"rmuc-v2";
pub(super) type Stream = BufReader<TlsStream<TcpStream>>;

// Use the same provider as the app's existing HTTPS and WebRTC clients.
#[expect(
    deprecated,
    reason = "Use the existing ring provider on Windows until a hybrid provider is supported on both CPU targets"
)]
pub(super) static PROVIDER: std::sync::LazyLock<Arc<CryptoProvider>> =
    std::sync::LazyLock::new(|| Arc::new(rustls::crypto::ring::default_provider()));

fn fingerprint(der: &[u8]) -> String {
    format!("{:x}", Sha256::digest(der))
}

#[derive(Debug)]
struct Tablet {
    pin: Option<String>,
}

impl ServerCertVerifier for Tablet {
    fn verify_server_cert(
        &self,
        leaf: &CertificateDer<'_>,
        chain: &[CertificateDer<'_>],
        _: &ServerName<'_>,
        _: &[u8],
        _: UnixTime,
    ) -> Result<ServerCertVerified, Error> {
        // Pairing authenticates the TLS exporter on both displays. All other
        // operations require the full enrolled pin before sending any data.
        if !chain.is_empty()
            || self
                .pin
                .as_ref()
                .is_some_and(|pin| fingerprint(leaf) != *pin)
        {
            return Err(Error::InvalidCertificate(
                rustls::CertificateError::ApplicationVerificationFailure,
            ));
        }
        Ok(ServerCertVerified::assertion())
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        vec![SignatureScheme::ECDSA_NISTP256_SHA256]
    }

    fn verify_tls13_signature(
        &self,
        msg: &[u8],
        cert: &CertificateDer<'_>,
        signed: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, Error> {
        verify_tls13_signature(
            msg,
            cert,
            signed,
            &PROVIDER.signature_verification_algorithms,
        )
    }

    fn verify_tls12_signature(
        &self,
        _: &[u8],
        _: &CertificateDer<'_>,
        _: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, Error> {
        Err(Error::General("TLS 1.3 required".into()))
    }
}

fn private(ip: IpAddr) -> bool {
    match ip.to_canonical() {
        IpAddr::V4(v) => {
            v.is_private() || v.is_link_local() || matches!(v.octets(), [100, 64..=127, _, _])
        }
        IpAddr::V6(v) => v.is_unique_local() || v.is_unicast_link_local(),
    }
}

struct Discovery(ServiceDaemon);

impl Drop for Discovery {
    fn drop(&mut self) {
        let _ = self.0.shutdown();
    }
}

async fn discover(pin: &str) -> Result<Vec<SocketAddr>> {
    let daemon = Discovery(ServiceDaemon::new()?);
    let replies = daemon.0.browse("_rmuc._tcp.local.")?;
    while let Ok(event) = replies.recv_async().await {
        if let ServiceEvent::ServiceResolved(service) = event
            && service.get_property_val_str("id") == Some(&pin[..12])
            && service.get_property_val_str("v") == Some("2")
            && service.get_port() != 0
        {
            return Ok(service
                .get_addresses()
                .iter()
                .take(8)
                .map(|addr| SocketAddr::new(addr.to_ip_addr(), service.get_port()))
                .collect());
        }
    }
    bail!("No tablet found")
}

async fn connect(dir: &Path, host: &str, peer: Option<&Peer>) -> Result<Stream> {
    let local = if_addrs::get_if_addrs()?;
    let (cert, key) = store::identity(dir, peer.is_none())?;
    let builder = ClientConfig::builder_with_provider(PROVIDER.clone())
        .with_protocol_versions(&[&rustls::version::TLS13])?;
    let tablet = Tablet {
        pin: peer.map(|p| p.pin.clone()),
    };
    let mut config = builder
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(tablet))
        .with_client_auth_cert(vec![cert], key)?;
    config.alpn_protocols = vec![ALPN.to_vec()];
    config.resumption = rustls::client::Resumption::disabled();
    let connector = TlsConnector::from(Arc::new(config));
    let mut routes = Vec::new();
    let lookup = async {
        if host.contains(':') {
            if let Ok(addr) = format!("[{host}]:{PORT}").parse() {
                routes.push(addr);
            }
        } else if let Ok(addrs) = lookup_host((host, PORT)).await {
            routes.extend(addrs.take(8));
        }
    };
    let _ = timeout(Duration::from_secs(3), lookup).await;
    // A reachable saved address needs no multicast traffic.
    for scan in [false, true] {
        if scan {
            let Some(peer) = peer.filter(|p| p.manual_host.is_none()) else {
                break;
            };
            routes = timeout(Duration::from_secs(2), discover(&peer.pin)).await??;
        }
        for route in routes.drain(..) {
            let ip = route.ip().to_canonical();
            if !private(ip) || local.iter().any(|a| a.ip().to_canonical() == ip) {
                continue;
            }
            let dial = async {
                let socket = TcpStream::connect(route).await?;
                socket.set_nodelay(true)?;
                let keep = TcpKeepalive::new()
                    .with_time(Duration::from_secs(30))
                    .with_interval(Duration::from_secs(5));
                let _ = SockRef::from(&socket).set_tcp_keepalive(&keep);
                let tls = connector
                    .connect(ServerName::IpAddress(ip.into()), socket)
                    .await?;
                ensure!(tls.get_ref().1.alpn_protocol() == Some(ALPN));
                Ok::<_, anyhow::Error>(BufReader::new(tls))
            };
            if let Ok(Ok(tls)) = timeout(Duration::from_secs(4), dial).await {
                return Ok(tls);
            }
        }
    }
    bail!("No reachable tablet")
}

pub(super) async fn open(dir: &Path, host: &str, peer: Option<&Peer>, op: &str) -> Result<Stream> {
    ensure!(store::valid_host(host) && (op == "pair") == peer.is_none());
    timeout(Duration::from_secs(14), async {
        let mut stream = connect(dir, host, peer).await?;
        control(&mut stream, op).await?;
        Ok(stream)
    })
    .await?
}

pub(super) async fn write(w: &mut (impl AsyncWrite + Unpin), bytes: &[u8]) -> Result<()> {
    w.write_all(bytes).await?;
    w.write_all(b"\n").await?;
    w.flush().await?;
    Ok(())
}

pub(super) async fn control(stream: &mut Stream, op: &str) -> Result<()> {
    let data = serde_json::to_vec(&serde_json::json!({"op": op}))?;
    write(stream, &data).await
}

pub(super) async fn line(stream: &mut (impl AsyncBufRead + Unpin), max: usize) -> Result<Vec<u8>> {
    let mut data = Vec::new();
    stream.take(max as u64).read_until(b'\n', &mut data).await?;
    ensure!(data.pop() == Some(b'\n'));
    Ok(data)
}

pub(super) async fn expect(stream: &mut Stream, op: &str) -> Result<()> {
    let reply: serde_json::Value = serde_json::from_slice(&line(stream, 1024).await?)?;
    ensure!(reply["op"] == op);
    Ok(())
}

pub(super) fn comparison(stream: &Stream) -> Result<(String, String)> {
    let tls = stream.get_ref().get_ref().1;
    let cert = tls
        .peer_certificates()
        .and_then(|c| c.first())
        .ok_or(Error::NoCertificatesPresented)?;
    let code = tls.export_keying_material([0u8; 4], b"EXPORTER-rmuc-pair-v2", None)?;
    Ok((
        fingerprint(cert),
        format!("{:08}", u32::from_be_bytes(code) % 100_000_000),
    ))
}
