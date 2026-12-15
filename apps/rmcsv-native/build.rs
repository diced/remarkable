use std::{env, path::PathBuf, process::Command};

fn main() {
    if env::var("CARGO_CFG_TARGET_OS").as_deref() == Ok("windows") {
        println!("cargo:rerun-if-changed=assets/windows.rc");
        println!("cargo:rerun-if-changed=assets/rmcsv.ico");
        embed_resource::compile(
            "assets/windows.rc",
            embed_resource::ParamsIncludeDirs(["assets"]),
        )
        .manifest_required()
        .expect("Failed to embed the Windows app icon");
        return;
    }
    let target = env::var("CARGO_CFG_TARGET_ARCH").unwrap();
    let arch = match target.as_str() {
        "aarch64" => "arm64",
        "x86_64" => "x86_64",
        _ => panic!("Unsupported Mac architecture"),
    };
    let out = PathBuf::from(env::var_os("OUT_DIR").unwrap());
    let sources = [
        "macos/ClipboardHost.swift",
        "macos/ClipboardNotifications.swift",
        "macos/Credentials.swift",
        "macos/Handwriting.swift",
        "macos/IndexPower.swift",
        "macos/SavePanel.swift",
        "macos/Tray.swift",
        "macos/Clipboard/ClipboardController.swift",
        "macos/Clipboard/ClipboardPolicy.swift",
        "macos/Clipboard/ClipboardTransfers.swift",
        "macos/Clipboard/Clipboard.swift",
        "macos/Clipboard/Connection.swift",
        "macos/Clipboard/Pairing.swift",
        "macos/Clipboard/PairingDialogs.swift",
        "macos/Clipboard/PairingSession.swift",
    ];
    for file in sources {
        println!("cargo:rerun-if-changed={file}");
    }
    println!("cargo:rerun-if-env-changed=DEVELOPER_DIR");
    println!("cargo:rerun-if-env-changed=MACOSX_DEPLOYMENT_TARGET");

    let tool = Command::new("xcrun")
        .args(["--find", "swiftc"])
        .output()
        .expect("Install the Xcode Command Line Tools");
    assert!(tool.status.success(), "Could not find swiftc");
    let swift = PathBuf::from(String::from_utf8(tool.stdout).unwrap().trim());
    let deployment = env::var("MACOSX_DEPLOYMENT_TARGET").unwrap_or_else(|_| "14.0".into());
    let status = Command::new("xcrun")
        .args(["--sdk", "macosx", "swiftc"])
        .args([
            "-parse-as-library",
            "-static",
            "-emit-library",
            "-module-name",
            "RMCSVClipboard",
        ])
        .arg("-target")
        .arg(format!("{arch}-apple-macosx{deployment}"))
        .arg("-module-cache-path")
        .arg(out.join("swift-cache"))
        .arg(if env::var("PROFILE").as_deref() == Ok("release") {
            "-O"
        } else {
            "-Onone"
        })
        .args(sources)
        .arg("-o")
        .arg(out.join("librmcsv_clipboard.a"))
        .status()
        .expect("Could not compile the Mac clipboard");
    assert!(status.success(), "Failed to compile the Mac clipboard");

    let runtime = swift
        .parent()
        .unwrap()
        .parent()
        .unwrap()
        .join("lib/swift/macosx");
    println!("cargo:rustc-link-search=native={}", out.display());
    println!("cargo:rustc-link-search=native={}", runtime.display());
    println!("cargo:rustc-link-search=native=/usr/lib/swift");
    println!("cargo:rustc-link-lib=framework=UniformTypeIdentifiers");
    println!("cargo:rustc-link-lib=framework=Vision");
    println!("cargo:rustc-link-lib=framework=IOKit");
    println!("cargo:rustc-link-lib=static=rmcsv_clipboard");
}
