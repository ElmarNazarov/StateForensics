use sha2::{Digest, Sha256};
use std::fs;
use std::io::{self, Write};
use std::path::{Path, PathBuf};

/// Content-addressed store on a local filesystem. Objects are immutable: a write of an
/// existing digest is verified against stored bytes; reads re-verify the digest.
pub struct Cas {
    root: PathBuf,
}

impl Cas {
    pub fn new(root: impl Into<PathBuf>) -> Self {
        Cas { root: root.into() }
    }

    fn path(&self, hex: &str) -> io::Result<PathBuf> {
        if hex.len() != 64 || !hex.bytes().all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase()) {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "invalid digest"));
        }
        Ok(self.root.join("sha256").join(&hex[..2]).join(&hex[2..]))
    }

    pub fn put(&self, bytes: &[u8]) -> io::Result<String> {
        let hex = hex::encode(Sha256::digest(bytes));
        let p = self.path(&hex)?;
        if p.exists() {
            if fs::read(&p)? != bytes {
                return Err(io::Error::other("CAS corruption: existing object differs"));
            }
            return Ok(format!("sha256:{hex}"));
        }
        fs::create_dir_all(p.parent().unwrap())?;
        let tmp = p.with_extension(format!("tmp-{}", std::process::id()));
        {
            let mut f = fs::File::create(&tmp)?;
            f.write_all(bytes)?;
            f.sync_all()?;
        }
        fs::rename(&tmp, &p)?;
        Ok(format!("sha256:{hex}"))
    }

    pub fn get(&self, digest: &str) -> io::Result<Vec<u8>> {
        let hex = digest.strip_prefix("sha256:").unwrap_or(digest);
        let bytes = fs::read(self.path(hex)?)?;
        if hex::encode(Sha256::digest(&bytes)) != hex {
            return Err(io::Error::other("CAS integrity failure"));
        }
        Ok(bytes)
    }

    pub fn delete(&self, digest: &str) -> io::Result<()> {
        let hex = digest.strip_prefix("sha256:").unwrap_or(digest);
        match fs::remove_file(self.path(hex)?) {
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(()),
            r => r,
        }
    }

    pub fn root(&self) -> &Path {
        &self.root
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn put_get_roundtrip_and_tamper_detection() {
        let dir = std::env::temp_dir().join(format!("sf-cas-{}", std::process::id()));
        let cas = Cas::new(&dir);
        let d = cas.put(b"hello").unwrap();
        assert_eq!(cas.get(&d).unwrap(), b"hello");
        assert_eq!(cas.put(b"hello").unwrap(), d);
        let hex = d.strip_prefix("sha256:").unwrap();
        std::fs::write(dir.join("sha256").join(&hex[..2]).join(&hex[2..]), b"evil").unwrap();
        assert!(cas.get(&d).is_err());
        assert!(cas.get("sha256:../../etc/passwd").is_err());
        std::fs::remove_dir_all(dir).ok();
    }
}
