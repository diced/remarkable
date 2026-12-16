//! Current-user DPAPI for the native clients. Optional entropy is part of the on-disk format.
use anyhow::{Context, Result, ensure};
use zeroize::Zeroizing;

pub enum Operation {
    Protect,
    Unprotect,
}

pub fn credential(
    operation: Operation,
    data: &[u8],
    purpose: Option<&[u8]>,
) -> Result<Zeroizing<Vec<u8>>> {
    use std::ptr::{null, null_mut};
    use windows_sys::Win32::{
        Foundation::LocalFree,
        Security::Cryptography::{
            CRYPT_INTEGER_BLOB, CRYPTPROTECT_UI_FORBIDDEN, CryptProtectData, CryptUnprotectData,
        },
    };
    use zeroize::Zeroize;

    let input = CRYPT_INTEGER_BLOB {
        cbData: data.len().try_into()?,
        pbData: data.as_ptr().cast_mut(),
    };
    let entropy = purpose
        .map(|value| -> Result<_> {
            Ok(CRYPT_INTEGER_BLOB {
                cbData: value.len().try_into()?,
                pbData: value.as_ptr().cast_mut(),
            })
        })
        .transpose()?;
    let entropy = entropy.as_ref().map_or(null(), std::ptr::from_ref);
    let mut output = CRYPT_INTEGER_BLOB::default();
    // SAFETY: DPAPI borrows input for this synchronous call. Use the
    // signed-in Windows user and never request a credential prompt.
    let ok = unsafe {
        match operation {
            Operation::Protect => CryptProtectData(
                &input,
                null(),
                entropy,
                null(),
                null(),
                CRYPTPROTECT_UI_FORBIDDEN,
                &mut output,
            ),
            Operation::Unprotect => CryptUnprotectData(
                &input,
                null_mut(),
                entropy,
                null(),
                null(),
                CRYPTPROTECT_UI_FORBIDDEN,
                &mut output,
            ),
        }
    };
    if ok == 0 {
        return Err(std::io::Error::last_os_error())
            .context("Could not access the saved credential for this Windows account.");
    }
    ensure!(
        !output.pbData.is_null(),
        "Windows returned an empty credential."
    );
    // SAFETY: DPAPI allocated this buffer and reported its byte length.
    // Clear both copies of sensitive data, including the OS allocation.
    unsafe {
        let bytes = std::slice::from_raw_parts_mut(output.pbData, output.cbData as usize);
        let result = Zeroizing::new(bytes.to_vec());
        bytes.zeroize();
        LocalFree(output.pbData.cast());
        Ok(result)
    }
}
