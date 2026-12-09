import AppKit
import Foundation

// Runs the app's transport and pasteboard implementation against the offscreen tablet harness.
@main struct MacHardware {
    static func main() {
        signal(SIGPIPE, SIG_IGN)
        guard CommandLine.arguments.count == 5, let port=Int(CommandLine.arguments[3]) else {exit(2)}
        let host=CommandLine.arguments[2]
        let storage=Pairings(directory:URL(fileURLWithPath:CommandLine.arguments[1],isDirectory:true))
        let pin=CommandLine.arguments[4]
        let board=NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        let clipboard=PasteboardBridge(board,sourceApp:{nil})
        let link=Channel()
        var phase=0, passed=false, failed=false
        func send(_ clip:Clip?) {
            guard let clip, let bytes=try? JSONEncoder().encode(clip), link.send(bytes) else {failed=true;return}
            clipboard.didSend(clip)
        }
        func settings(_ obj:[String:Any]) {
            guard let bytes=try? JSONSerialization.data(withJSONObject:obj),link.send(bytes) else {failed=true;return}
        }
        link.closed={if !passed {failed=true}}
        link.received={ data in
            guard let object=(try? JSONSerialization.jsonObject(with:data)) as? [String:Any] else {failed=true;return}
            switch object["op"] as? String {
            case "state":
                if phase==0 {
                    guard object["auto"] as? Bool==false else {failed=true;return}
                    phase=1;settings(["op":"settings","auto":true])
                } else if phase==1 && object["auto"] as? Bool==true && object["tablet"] as? Bool==true {
                    phase=2;board.clearContents();board.setString("rmuc-Qt-✓",forType:.string)
                    send(clipboard.read(manual:true,ttl:90))
                } else if phase==5 && object["paused"] as? Bool==true {passed=true}
            case "clear": clipboard.clearOwned()
            case "item":
                guard let clip=try? JSONDecoder().decode(Clip.self,from:data),clipboard.accept(clip) else {failed=true;return}
                if phase==2 && board.string(forType:.string)=="rmuc-field-return" {
                    phase=3
                    // A 3×2 sRGB red PNG with known pixels, independent of the display profile.
                    let png = "iVBORw0KGgoAAAANSUhEUgAAAAMAAAACCAIAAAASFvFNAAAAEElEQVR4nGP4z8AAQQxwFgBB0gX7h/C5SAAAAABJRU5ErkJggg=="
                    guard let raw = Data(base64Encoded: png) else {failed=true;return}
                    board.clearContents();board.setData(raw,forType:.png)
                    send(clipboard.read(manual:true,ttl:90))
                } else if phase==3, let raw=board.data(forType:.png), let img=NSBitmapImageRep(data:raw),
                          img.pixelsWide==2 && img.pixelsHigh==3,
                          let corner=img.colorAt(x:0,y:0)?.usingColorSpace(.sRGB),
                          corner.redComponent>0.98 && corner.greenComponent>0.98 && corner.blueComponent>0.98 && corner.alphaComponent>0.98 {
                    phase=4;settings(["op":"ack","id":clip.id])
                } else if phase==4, let raw=board.data(forType:.png), let img=NSBitmapImageRep(data:raw),
                          let corner=img.colorAt(x:0,y:0), let ink=img.colorAt(x:1,y:1)?.usingColorSpace(.sRGB),
                          corner.alphaComponent<0.01 && ink.blueComponent>0.98 && ink.alphaComponent>0.98 {
                    phase=5;settings(["op":"ack","id":clip.id])
                } else {failed=true}
            default: failed=true
            }
        }
        do { try link.start(storage.arguments("sync",Endpoint(host:host,port:port),pin:pin)) }
        catch {exit(3)}
        let end=Date().addingTimeInterval(45)
        while !passed && !failed && Date()<end {RunLoop.main.run(until:Date().addingTimeInterval(0.05))}
        link.stop()
        guard passed else {fputs("Mac hardware exchange failed at stage \(phase)\n",stderr);exit(4)}
        print("PASS: Swift transport and private AppKit pasteboard exchanged text and verified both opaque and transparent selection PNGs.")
    }
}
