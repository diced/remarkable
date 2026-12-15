import CryptoKit
import Foundation
import LocalAuthentication
import os

// Both the reader and the clipboard helper use this bridge. The file contains
// only an enclave-wrapped private key and an authenticated HPKE message.
private struct ProtectedCredential: Codable {
    let version: UInt8
    let key: Data
    let encapsulated: Data
    let sealed: Data

    private typealias PrivateKey = SecureEnclave.P256.KeyAgreement.PrivateKey
    private static let suite = HPKE.Ciphersuite.P256_SHA256_AES_GCM_256

    private static func context() -> LAContext {
        let context = LAContext()
        context.interactionNotAllowed = true
        return context
    }

    private struct WrappingKey {
        let publicKey: P256.KeyAgreement.PublicKey
        let representation: Data
    }

    // Keep only the public key and its device-bound representation between
    // checkpoints. A locked Mac can retry after unlock without relaunching.
    private static let cached = OSAllocatedUnfairLock<WrappingKey?>(initialState: nil)

    static func protect(_ input: Data, info: Data) throws -> Data {
        let key = try cached.withLock { cached in
            if let cached { return cached }
            let key = try PrivateKey(authenticationContext: context())
            let value = WrappingKey(publicKey: key.publicKey, representation: key.dataRepresentation)
            cached = value
            return value
        }
        var sender = try HPKE.Sender(recipientKey: key.publicKey, ciphersuite: suite, info: info)
        let record = ProtectedCredential(
            version: 1, key: key.representation, encapsulated: sender.encapsulatedKey,
            sealed: try sender.seal(input))
        let encoder = PropertyListEncoder()
        encoder.outputFormat = .binary
        return try encoder.encode(record)
    }

    static func unprotect(_ input: Data, info: Data) throws -> Data {
        let record = try PropertyListDecoder().decode(Self.self, from: input)
        guard record.version == 1 else { throw CryptoKitError.unwrapFailure }
        let key = try PrivateKey(dataRepresentation: record.key, authenticationContext: context())
        var recipient = try HPKE.Recipient(
            privateKey: key, ciphersuite: suite, info: info, encapsulatedKey: record.encapsulated)
        return try recipient.open(record.sealed)
    }
}

@_cdecl("rmcsv_credential_available")
public func rmcsvCredentialAvailable() -> Int32 {
    SecureEnclave.isAvailable ? 1 : 0
}

// The caller owns both buffers and clears any plaintext after the call.
// Return the byte count, or zero on failure. Never prompt or fall back to disk.
@_cdecl("rmcsv_credential")
public func rmcsvCredential(
    _ purpose: Int32, _ sealing: Int32, _ input: UnsafePointer<UInt8>, _ length: Int32,
    _ output: UnsafeMutablePointer<UInt8>, _ capacity: Int32
) -> Int32 {
    autoreleasepool {
        guard SecureEnclave.isAvailable, length > 0, capacity > 0 else { return 0 }
        let info: Data
        switch purpose {
        case 1: info = Data("rmcsv/desktop/reader/v1".utf8)
        case 2: info = Data("rmcsv/desktop/clipboard/v1".utf8)
        default: return 0
        }
        let bytes = Data(bytesNoCopy: UnsafeMutableRawPointer(mutating: input), count: Int(length), deallocator: .none)
        do {
            var result: Data
            switch sealing {
            case 0: result = try ProtectedCredential.unprotect(bytes, info: info)
            case 1: result = try ProtectedCredential.protect(bytes, info: info)
            default: return 0
            }
            defer { if sealing == 0 { result.resetBytes(in: 0..<result.count) } }
            guard !result.isEmpty, result.count <= Int(capacity) else { return 0 }
            result.copyBytes(to: output, count: result.count)
            return Int32(result.count)
        } catch {
            return 0
        }
    }
}
