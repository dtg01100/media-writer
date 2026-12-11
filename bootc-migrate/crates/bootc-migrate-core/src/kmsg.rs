//! Kernel fs-verity failure reports during a migration (tuna-os/media-writer#167, #431, #483).
//!
//! A read of an fs-verity file whose data does not match its Merkle tree
//! makes the kernel log `fs-verity (<dev>, inode <n>): FILE CORRUPTED!`. A
//! caller does not always see an error for it: a failed readahead leaves the
//! page out of date, and the read that follows retries it. On btrfs the
//! source kernels log many such failures while the migration writes and
//! reads the composefs store, and the read-back check of Phase 3 still
//! passed (upstream E2E run 48769570598: 76 reports, "Verified 156489
//! composefs objects"). So the read-back check alone does not prove the
//! store is sound. The migration also requires that the kernel reported no
//! fs-verity failure while it built and read the store.
//!
//! `/dev/kmsg` gives each record a sequence number. The migration records
//! the last one before Phase 0 and looks only at the records after it.

use anyhow::{Context, Result};
use std::io::{ErrorKind, Read};
use std::os::unix::fs::OpenOptionsExt;
use std::sync::OnceLock;

const KMSG: &str = "/dev/kmsg";
/// Maximum `/dev/kmsg` record size in Linux (`CONSOLE_EXT_LOG_MAX` is 8192).
const KMSG_RECORD_BUF_LEN: usize = 8192;

/// The sequence number of the last kernel log record before the migration.
static BASELINE: OnceLock<u64> = OnceLock::new();

/// One `/dev/kmsg` record: `<prio>,<seq>,<usec>,<flags>[,...];<message>`.
/// Returns its sequence number and message, or `None` for a continuation
/// line (` KEY=value`) or a malformed record.
pub fn parse_record(record: &str) -> Option<(u64, &str)> {
    let (header, message) = record.split_once(';')?;
    let seq = header.split(',').nth(1)?.parse().ok()?;
    Some((seq, message.trim_end()))
}

/// Whether a kernel message is an fs-verity data failure.
pub fn is_verity_failure(message: &str) -> bool {
    message.starts_with("fs-verity") && message.contains("FILE CORRUPTED")
}

/// The fs-verity failure messages after `baseline` in `records`.
pub fn verity_failures_after<'a>(
    records: impl IntoIterator<Item = &'a str>,
    baseline: u64,
) -> Vec<String> {
    records
        .into_iter()
        .filter_map(parse_record)
        .filter(|(seq, message)| *seq > baseline && is_verity_failure(message))
        .map(|(_, message)| message.to_string())
        .collect()
}

/// Every record now in the kernel log buffer. `/dev/kmsg` returns one record
/// per read and EAGAIN at the end when opened non-blocking. EPIPE means
/// records were overwritten before they were read; reading goes on.
fn read_records() -> Result<Vec<String>> {
    let mut kmsg = std::fs::OpenOptions::new()
        .read(true)
        .custom_flags(rustix::fs::OFlags::NONBLOCK.bits() as i32)
        .open(KMSG)
        .with_context(|| format!("opening {KMSG}"))?;
    read_records_from(&mut kmsg)
}

fn read_records_from(kmsg: &mut impl Read) -> Result<Vec<String>> {
    let mut records = Vec::new();
    let mut buf = vec![0u8; KMSG_RECORD_BUF_LEN];
    loop {
        match kmsg.read(&mut buf) {
            Ok(0) => break,
            Ok(n) => records.push(String::from_utf8_lossy(&buf[..n]).into_owned()),
            Err(e) if e.kind() == ErrorKind::WouldBlock => break,
            Err(e) if e.raw_os_error() == Some(rustix::io::Errno::PIPE.raw_os_error()) => {}
            Err(e) => return Err(e).with_context(|| format!("reading {KMSG}")),
        }
    }
    Ok(records)
}

/// Record where the kernel log stands before the migration writes anything.
/// When `/dev/kmsg` cannot be read, the later check has nothing to compare
/// against and is skipped with a warning.
pub fn record_baseline() {
    match read_records() {
        Ok(records) => {
            let last = records
                .iter()
                .filter_map(|r| parse_record(r))
                .map(|(seq, _)| seq)
                .max()
                .unwrap_or(0);
            let _ = BASELINE.set(last);
        }
        Err(e) => eprintln!(
            "Warning: cannot read the kernel log ({e:#}); fs-verity failures the kernel \
             reports during the migration will not be checked."
        ),
    }
}

/// The fs-verity failures the kernel reported since [`record_baseline`].
/// Empty when no baseline was recorded.
pub fn verity_failures_since_baseline() -> Result<Vec<String>> {
    let Some(&baseline) = BASELINE.get() else {
        return Ok(Vec::new());
    };
    let records = read_records()?;
    Ok(verity_failures_after(
        records.iter().map(String::as_str),
        baseline,
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::VecDeque;

    #[test]
    fn records_parse_to_sequence_and_message() {
        let cases = [
            (
                "verity failure record",
                "3,1234,482278168,-;fs-verity (vda3, inode 496829): FILE CORRUPTED! pos=9175040\n",
                Some((
                    1234,
                    "fs-verity (vda3, inode 496829): FILE CORRUPTED! pos=9175040",
                )),
            ),
            (
                "record with extra header flags",
                "6,7,100,c,caller=T1;hello",
                Some((7, "hello")),
            ),
            ("continuation line", " SUBSYSTEM=block", None),
            ("malformed record", "garbage", None),
        ];

        for (name, input, expected) in cases {
            assert_eq!(parse_record(input), expected, "{name}");
        }
    }

    /// The messages of upstream E2E run 48769570598, and what must not count.
    #[test]
    fn only_verity_failures_after_the_baseline_count() {
        let records = [
            "3,10,1,-;fs-verity (vda3, inode 1): FILE CORRUPTED! pos=0, level=-1",
            "6,11,2,-;BTRFS info (device vda3): setting compat-ro feature flag for VERITY (0x4)",
            "3,12,3,-;fs-verity (vda3, inode 496829): FILE CORRUPTED! pos=9175040, level=-1",
            "4,13,4,-;fsverity_msg: 2 callbacks suppressed",
            "3,14,5,-;fs-verity (loop0, inode 7): FILE CORRUPTED! pos=4096, level=0",
        ];
        let found = verity_failures_after(records, 10);
        assert_eq!(found.len(), 2, "{found:?}");
        assert!(found[0].contains("inode 496829"));
        assert!(found[1].contains("loop0"));
        assert!(verity_failures_after(records, 14).is_empty());
    }

    struct MockKmsg(VecDeque<std::io::Result<Vec<u8>>>);

    impl Read for MockKmsg {
        fn read(&mut self, buf: &mut [u8]) -> std::io::Result<usize> {
            match self.0.pop_front() {
                None => Ok(0),
                Some(Ok(bytes)) => {
                    let n = bytes.len().min(buf.len());
                    buf[..n].copy_from_slice(&bytes[..n]);
                    Ok(n)
                }
                Some(Err(e)) => Err(e),
            }
        }
    }

    #[test]
    fn read_records_continues_past_epipe_and_stops_on_eagain() {
        let mut mock = MockKmsg(VecDeque::from([
            Ok(b"6,1,1,-;first\n".to_vec()),
            Err(std::io::Error::from_raw_os_error(
                rustix::io::Errno::PIPE.raw_os_error(),
            )),
            Ok(b"3,5,2,-;fs-verity (vda3, inode 9): FILE CORRUPTED!\n".to_vec()),
            Err(std::io::Error::from(ErrorKind::WouldBlock)),
            Ok(b"6,6,3,-;after eagain\n".to_vec()),
        ]));

        let records = read_records_from(&mut mock).unwrap();
        assert_eq!(
            records,
            vec![
                "6,1,1,-;first\n",
                "3,5,2,-;fs-verity (vda3, inode 9): FILE CORRUPTED!\n",
            ]
        );
    }

    #[test]
    fn read_records_propagates_other_io_errors() {
        let mut mock = MockKmsg(VecDeque::from([Err(std::io::Error::from(
            ErrorKind::PermissionDenied,
        ))]));

        let err = read_records_from(&mut mock).unwrap_err();
        assert!(err.to_string().contains("/dev/kmsg"), "{err:#}");
    }
}
