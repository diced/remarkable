import { waitForSignal } from '../../lib/waitForSignal';
import { maxFrame } from './screenProtocol';

export type NativeSignal = {
  type: string;
  peer?: string;
  iceServers?: RTCIceServer[];
  nativeRelay?: boolean;
  description?: string;
  sdp?: string;
  candidate?: string;
  mid?: string;
};

export class ScreenConnectionError extends Error {}

// xochitl creates the channel and sends native framebuffer and pen updates.
export class NativePeer {
  private pc: RTCPeerConnection;
  private channel?: RTCDataChannel;
  private stopped = false;
  private reconnectTimer?: ReturnType<typeof setTimeout>;
  private candidates: RTCIceCandidateInit[] = [];
  private answered = false;

  constructor(
    iceServers: RTCIceServer[],
    private receive: (data: Uint8Array<ArrayBuffer>) => Promise<void>,
    private end: (reason: Error) => void,
  ) {
    this.pc = new RTCPeerConnection({ iceServers });
    const connectionFailed = () =>
      this.end(
        new ScreenConnectionError('WebRTC could not reach the tablet. Check the network or TURN settings.'),
      );
    this.pc.ondatachannel = ({ channel }) => this.attach(channel);
    this.pc.onconnectionstatechange = () => {
      if (this.stopped) return;
      clearTimeout(this.reconnectTimer);
      const state = this.pc.connectionState;
      if (state === 'failed' || state === 'closed') connectionFailed();
      // A network handoff can strand the data channel while signaling stays live.
      if (state === 'disconnected') this.reconnectTimer = setTimeout(connectionFailed, 4000);
    };
  }
  private attach(channel: RTCDataChannel) {
    if (this.stopped || this.channel) {
      channel.close();
      return;
    }
    this.channel = channel;
    channel.binaryType = 'arraybuffer';
    let greeted = false;
    const greet = () => {
      if (!greeted) {
        greeted = true;
        channel.send(new TextEncoder().encode('reMarkable\0\0'));
      }
    };
    channel.onopen = greet;
    if (channel.readyState === 'open') greet();
    channel.onclose = () => {
      if (!this.stopped) this.end(new ScreenConnectionError('The screen data channel closed.'));
    };
    channel.onerror = () => {
      if (!this.stopped) this.end(new ScreenConnectionError('The screen data channel failed.'));
    };
    let queue = Promise.resolve(),
      bytes = 0,
      messages = 0;
    channel.onmessage = ({ data }) => {
      if (this.stopped || !(data instanceof ArrayBuffer)) return;
      // The decoder can transfer this buffer to its worker, which sets data.byteLength to zero.
      const size = data.byteLength;
      bytes += size;
      messages++;
      if (bytes > 2 * maxFrame || messages > 1024) {
        this.end(new Error('The browser fell behind the live screen.'));
        return;
      }
      queue = queue
        .then(async () => {
          try {
            if (!this.stopped) await this.receive(new Uint8Array(data));
          } finally {
            bytes -= size;
            messages--;
          }
        })
        .catch(this.end);
    };
  }

  async signal(msg: NativeSignal, stop: AbortSignal): Promise<string | undefined> {
    const pc = this.pc;
    // WebRTC operations have no AbortSignal and may never settle after close.
    const run = <T>(start: () => Promise<T>) => {
      stop.throwIfAborted();
      return waitForSignal(start(), stop);
    };
    const add = (candidate: RTCIceCandidateInit) => run(() => pc.addIceCandidate(candidate).catch(() => {}));
    if (msg.type === 'candidate' && msg.candidate) {
      const candidate = { candidate: msg.candidate, sdpMid: msg.mid || '0' };
      if (pc.remoteDescription) await add(candidate);
      else if (this.candidates.length < 128) this.candidates.push(candidate);
      return;
    }
    if (msg.type !== 'offer' || this.answered) return;
    await run(() => pc.setRemoteDescription({ type: 'offer', sdp: msg.description || msg.sdp }));
    for (const candidate of this.candidates) await add(candidate);
    this.candidates = [];
    const answer = await run(() => pc.createAnswer());
    await run(() => pc.setLocalDescription(answer));
    // Some firmware cannot handle trickled browser mDNS candidates. Gather the
    // complete answer, including TURN candidates, before forwarding it to xochitl.
    if (pc.iceGatheringState !== 'complete' && !stop.aborted) {
      await new Promise<void>((resolve) => {
        const finish = () => {
          clearTimeout(timer);
          pc.removeEventListener('icegatheringstatechange', change);
          stop.removeEventListener('abort', finish);
          resolve();
        };
        const change = () => {
          if (pc.iceGatheringState === 'complete') finish();
        };
        const timer = setTimeout(finish, 5000);
        stop.addEventListener('abort', finish, { once: true });
        pc.addEventListener('icegatheringstatechange', change);
        change();
      });
    }
    stop.throwIfAborted();
    this.answered = true;
    return pc.localDescription?.sdp;
  }

  close(sendShutdown: boolean) {
    this.stopped = true;
    clearTimeout(this.reconnectTimer);
    if (sendShutdown && this.channel?.readyState === 'open') {
      try {
        this.channel.send(new Uint8Array([0, 0, 0, 101]));
      } catch {
        /* Already closed. */
      }
    }
    this.pc.close();
  }
}
