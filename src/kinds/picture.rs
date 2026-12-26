//! Cover images, for any kind that embeds them.
//!
//! These follow turnip's rules, and the same input always gives the same
//! bytes, since covers are compared exactly.

use std::io::Cursor;

use ::image::codecs::jpeg::JpegEncoder;
use ::image::imageops::{self, FilterType};
use ::image::metadata::Orientation;
use ::image::{
    DynamicImage, ImageDecoder, ImageError, ImageFormat, ImageReader,
    ImageResult, Limits, Rgb, RgbImage,
};

use crate::core::Thumbnail;

/// Names the rules below. Has to change whenever they give other bytes, which
/// `copies_have_not_changed` notices, since results are cached.
pub const RULES: &str = "cover-3";

/// The longest side of an embedded copy.
pub const MAX_SIDE: u32 = 1024;
const QUALITY: u8 = 90;

/// The longest side that a JPEG can have.
pub const MAX_JPEG_SIDE: u32 = u16::MAX as u32;

/// The most bytes an embedded picture can take. A FLAC has 24 bits for the size
/// of one, with its type and description, and every file gets the same.
pub const MAX_SIZE: usize = (1 << 24) - 1024;

/// The most memory a decoded image may take. This is enough for 16384x16384
/// pixels with transparency.
const MAX_DECODED: u64 = 1 << 30;

pub struct Info {
    format: ImageFormat,
    width: u32,
    height: u32,
    /// Whether it is a progressive JPEG, which some players can't show.
    progressive: bool,
}

impl Info {
    /// Reads an image's header.
    pub fn of(data: &[u8]) -> Result<Self, String> {
        let mut reader = ImageReader::new(Cursor::new(data));
        let format = match ::image::guess_format(data) {
            Ok(format @ (ImageFormat::Jpeg | ImageFormat::Png)) => format,
            _ => return Err("not a JPEG or PNG image".into()),
        };
        reader.set_format(format);
        let (width, height) =
            reader.into_dimensions().map_err(|e| e.to_string())?;
        if width == 0 || height == 0 {
            return Err("the image is empty".into());
        }
        Ok(Info {
            format,
            width,
            height,
            progressive: format == ImageFormat::Jpeg && progressive(data),
        })
    }

    pub fn extension(&self) -> &'static str {
        match self.format {
            ImageFormat::Png => "png",
            _ => "jpg",
        }
    }

    /// The side to rank covers by. A wide scan of a whole sleeve doesn't beat
    /// a square front this way.
    pub fn shorter_side(&self) -> u32 {
        self.width.min(self.height)
    }

    /// Whether no side is over `most`.
    fn fits(&self, most: u32) -> bool {
        self.width.max(self.height) <= most
    }
}

/// Describes an image for the review.
pub fn describe(data: &[u8]) -> String {
    let size = data.len();
    let Ok(info) = Info::of(data) else {
        return format!("unreadable image, {size} bytes");
    };
    let format = match info.format {
        ImageFormat::Png => "PNG",
        _ if info.progressive => "progressive JPEG",
        _ => "JPEG",
    };
    format!("{}x{} {format}, {size} bytes", info.width, info.height)
}

/// The copy of an image to embed, a JPEG that isn't progressive. One that
/// already is that and fits is returned as it is.
pub fn embedded(data: Vec<u8>) -> Result<Vec<u8>, String> {
    let info = Info::of(&data)?;
    // Decoded even if it is used as it is, to find damage.
    let (image, _) = decode_whole(&data, &info)?;
    let usable = info.format == ImageFormat::Jpeg && !info.progressive;
    if usable && info.fits(MAX_SIDE) && data.len() <= MAX_SIZE {
        return Ok(data);
    }
    encode(image, MAX_SIDE)
}

/// A JPEG of an image that simple players can show, with no side over `most`.
/// One that already is that is returned as it is.
pub fn baseline(data: Vec<u8>, most: u32) -> Result<Vec<u8>, String> {
    let info = Info::of(&data)?;
    let (image, turned) = decode_whole(&data, &info)?;
    let usable = info.format == ImageFormat::Jpeg && simple(&data) && !turned;
    if usable && info.fits(most) {
        return Ok(data);
    }
    encode(image, most)
}

/// An image with no side over `most`. One that already fits is returned as it
/// is, whatever its format, and a larger one becomes a baseline JPEG.
pub fn scaled(data: Vec<u8>, most: u32) -> Result<Vec<u8>, String> {
    let info = Info::of(&data)?;
    if info.fits(most) {
        return Ok(data);
    }
    encode(decode_whole(&data, &info)?.0, most)
}

/// Makes a baseline JPEG with no side over `most`.
fn encode(image: DynamicImage, most: u32) -> Result<Vec<u8>, String> {
    let mut image = on_black(image);
    let (width, height) = image.dimensions();
    if width.max(height) > most {
        let (width, height) = fit(width, height, most);
        let filter = FilterType::CatmullRom;
        image = imageops::resize(&image, width, height, filter);
    }
    let mut out = Vec::new();
    JpegEncoder::new_with_quality(&mut out, QUALITY)
        .encode_image(&image)
        .map_err(|e| e.to_string())?;
    Ok(out)
}

/// The longest side of an image shown in the terminal.
const MAX_SHOWN: u32 = 480;

/// A small copy of an image to show, if it can be read.
pub fn thumbnail(data: &[u8]) -> Option<Thumbnail> {
    let mut image = on_black(decode(data, &Info::of(data).ok()?).ok()?.0);
    if image.width().max(image.height()) > MAX_SHOWN {
        let (width, height) = fit(image.width(), image.height(), MAX_SHOWN);
        image = imageops::thumbnail(&image, width, height);
    }
    let (width, height) = image.dimensions();
    let mut png = Cursor::new(Vec::new());
    image.write_to(&mut png, ImageFormat::Png).ok()?;
    Some(Thumbnail {
        png: png.into_inner(),
        width,
        height,
    })
}

/// Like `decode`, but fails if the end is missing.
fn decode_whole(
    data: &[u8],
    info: &Info,
) -> Result<(DynamicImage, bool), String> {
    if info.format == ImageFormat::Jpeg && cut_short(data) {
        return Err("the image is cut short".into());
    }
    decode(data, info)
}

/// The pixels of an image as they are meant to be shown, and whether they had
/// to be turned or mirrored for that, as its EXIF data says.
fn decode(data: &[u8], info: &Info) -> Result<(DynamicImage, bool), String> {
    let pixels = || -> ImageResult<_> {
        let mut limits = Limits::default();
        limits.max_alloc = Some(MAX_DECODED);
        let mut reader =
            ImageReader::with_format(Cursor::new(data), info.format);
        reader.limits(limits.clone());
        let mut decoder = reader.into_decoder()?;
        limits.reserve(decoder.total_bytes())?;
        decoder.set_limits(limits)?;
        // Damaged EXIF data doesn't matter.
        let turn = decoder.orientation().unwrap_or(Orientation::NoTransforms);
        let mut image = DynamicImage::from_decoder(decoder)?;
        image.apply_orientation(turn);
        Ok((image, turn != Orientation::NoTransforms))
    };
    pixels().map_err(|e| match e {
        ImageError::Limits(_) => format!(
            "{}x{} pixels are too many to decode",
            info.width, info.height
        ),
        e => e.to_string(),
    })
}

/// Scales a size so that its longer side is `most`. The other side is rounded to
/// the nearest pixel.
fn fit(width: u32, height: u32, most: u32) -> (u32, u32) {
    let long = u64::from(width.max(height));
    let short = u64::from(width.min(height));
    let scaled = (short * u64::from(most) + long / 2) / long;
    let scaled = scaled.max(1) as u32;
    match height > width {
        true => (scaled, most),
        false => (most, scaled),
    }
}

/// Drops transparency, which JPEG doesn't have. As in turnip, what is behind
/// it is black.
fn on_black(image: DynamicImage) -> RgbImage {
    if !image.color().has_alpha() {
        return image.into_rgb8();
    }
    let image = image.into_rgba8();
    RgbImage::from_fn(image.width(), image.height(), |x, y| {
        let [r, g, b, alpha] = image.get_pixel(x, y).0;
        let blend = |c| ((u16::from(c) * u16::from(alpha) + 127) / 255) as u8;
        Rgb([r, g, b].map(blend))
    })
}

fn progressive(jpeg: &[u8]) -> bool {
    markers(jpeg).any(|(marker, _)| matches!(marker, 0xc2 | 0xc6 | 0xca | 0xce))
}

/// Whether a JPEG is a baseline one in gray or color with 8 bits, and not, for
/// example, extended or CMYK.
fn simple(jpeg: &[u8]) -> bool {
    let frame = markers(jpeg).find(|(marker, _)| *marker == 0xc0);
    // The marker, length, bits, height, width, and number of components.
    frame.is_some_and(|(_, at)| {
        jpeg.get(at + 4) == Some(&8) && matches!(jpeg.get(at + 9), Some(1 | 3))
    })
}

/// Whether the end of a JPEG is missing, which decoders fill with gray.
fn cut_short(jpeg: &[u8]) -> bool {
    let scan = markers(jpeg).find(|(marker, _)| *marker == 0xda);
    // Inside a scan, 0xff is never followed by this.
    scan.is_none_or(|(_, at)| !jpeg[at..].windows(2).any(|w| w == [0xff, 0xd9]))
}

/// The markers of a JPEG up to its first scan, and where each one is.
fn markers(jpeg: &[u8]) -> impl Iterator<Item = (u8, usize)> {
    let mut at = 2;
    std::iter::from_fn(move || {
        while jpeg.get(at..at + 2)? == [0xff, 0xff] {
            at += 1;
        }
        let &[0xff, marker] = jpeg.get(at..at + 2)? else {
            return None;
        };
        let found = (marker, at);
        at = match marker {
            // The first scan is the last to be found.
            0xda | 0xd9 => jpeg.len(),
            0x01 | 0xd0..=0xd8 => at + 2,
            _ => {
                let size = jpeg.get(at + 2..at + 4)?;
                at + 2 + usize::from(u16::from_be_bytes([size[0], size[1]]))
            }
        };
        Some(found)
    })
}

#[cfg(test)]
mod tests {
    use ::image::{GrayImage, Rgba, RgbaImage};

    use super::*;
    use crate::core::Data;

    fn encode(image: impl Into<DynamicImage>, format: ImageFormat) -> Vec<u8> {
        let mut out = Cursor::new(Vec::new());
        image.into().write_to(&mut out, format).unwrap();
        out.into_inner()
    }

    fn gradient(width: u32, height: u32) -> RgbImage {
        RgbImage::from_fn(width, height, |x, y| {
            Rgb([(x * 7) as u8, (y * 5) as u8, (x + y) as u8])
        })
    }

    fn size(data: &[u8]) -> (u32, u32) {
        let info = Info::of(data).unwrap();
        assert_eq!(info.format, ImageFormat::Jpeg);
        assert!(markers(data).any(|(marker, _)| marker == 0xc0));
        (info.width, info.height)
    }

    /// Made with `cjpeg -progressive`, since the encoder here can't.
    const PROGRESSIVE: &[u8] = include_bytes!("../../tests/progressive.jpg");

    #[test]
    fn small_baseline_jpegs_are_kept() {
        for (w, h) in [(1, 1), (1024, 1024), (300, 1024)] {
            let data = encode(gradient(w, h), ImageFormat::Jpeg);
            assert_eq!(embedded(data.clone()).unwrap(), data);
        }
    }

    #[test]
    fn jpegs_of_too_many_bytes_are_encoded_again() {
        let mut data = encode(gradient(300, 200), ImageFormat::Jpeg);
        data.resize(MAX_SIZE, 0);
        assert!(embedded(data.clone()).unwrap() == data);
        data.push(0);
        let copy = embedded(data).unwrap();
        assert!(copy.len() < 1 << 20);
        assert_eq!(size(&copy), (300, 200));
    }

    #[test]
    fn others_become_baseline_jpegs_that_fit() {
        for (w, h, want) in [
            (500, 400, (500, 400)),
            (2048, 1025, (1024, 513)),
            (1025, 2050, (512, 1024)),
            (3000, 1, (1024, 1)),
        ] {
            let data = encode(gradient(w, h), ImageFormat::Png);
            assert_eq!(size(&embedded(data).unwrap()), want);
        }
        let data = encode(gradient(1025, 1025), ImageFormat::Jpeg);
        assert_eq!(size(&embedded(data).unwrap()), (1024, 1024));

        assert!(describe(PROGRESSIVE).starts_with("24x24 progressive JPEG"));
        let copy = embedded(PROGRESSIVE.to_vec()).unwrap();
        assert_eq!(size(&copy), (24, 24));
    }

    #[test]
    fn only_larger_images_are_scaled() {
        for format in [ImageFormat::Jpeg, ImageFormat::Png] {
            for (w, h) in [(500, 500), (20, 500), (1, 1)] {
                let data = encode(gradient(w, h), format);
                assert!(scaled(data.clone(), 500).unwrap() == data);
            }
            for (w, h, want) in [(501, 300, (500, 299)), (90, 900, (50, 500))] {
                let data = encode(gradient(w, h), format);
                assert_eq!(size(&scaled(data, 500).unwrap()), want);
            }
            let mut data = encode(gradient(600, 600), format);
            data.truncate(data.len() / 2);
            assert!(scaled(data, 500).is_err());
        }
        let data = encode(gradient(1000, 700), ImageFormat::Jpeg);
        let copy = scaled(data, 500).unwrap();
        // See `copies_have_not_changed`.
        assert_eq!(Data::hash(&copy).hex(), "2fdbe870fc488dfabbee9cc4e2091a55");
    }

    #[test]
    fn baseline_jpegs_have_any_limit() {
        let mut small = encode(gradient(500, 300), ImageFormat::Jpeg);
        // The limit on bytes is only for embedding.
        small.resize(MAX_SIZE + 1, 0);
        assert!(baseline(small.clone(), 500).unwrap() == small);
        assert_eq!(size(&baseline(small, 499).unwrap()), (499, 299));
        // Larger than what is embedded, and never scaled up.
        for format in [ImageFormat::Jpeg, ImageFormat::Png] {
            let large = encode(gradient(1500, 1100), format);
            let copy = baseline(large.clone(), MAX_JPEG_SIDE).unwrap();
            assert_eq!(size(&copy), (1500, 1100));
            assert_eq!(copy == large, format == ImageFormat::Jpeg);
        }
        let copy = baseline(PROGRESSIVE.to_vec(), 500).unwrap();
        assert_eq!(size(&copy), (24, 24));
    }

    /// Adds EXIF data with only an orientation.
    fn oriented(jpeg: &[u8], orientation: u8) -> Vec<u8> {
        let mut out = b"\xff\xd8\xff\xe1\0\x22Exif\0\0MM\0\x2a\0\0\0\x08\
                        \0\x01\x01\x12\0\x03\0\0\0\x01\0"
            .to_vec();
        out.extend([orientation, 0, 0, 0, 0, 0, 0]);
        out.extend(&jpeg[2..]);
        out
    }

    /// Red on the left and blue on the right.
    fn halves(width: u32, height: u32) -> RgbImage {
        RgbImage::from_fn(width, height, |x, _| match x < width / 2 {
            true => Rgb([255, 0, 0]),
            false => Rgb([0, 0, 255]),
        })
    }

    /// Whether the corner at the top left and the one opposite are red.
    fn red_corners(image: &[u8]) -> (bool, bool) {
        let image = ::image::load_from_memory(image).unwrap().into_rgb8();
        let red = |x, y| image.get_pixel(x, y).0[0] > 128;
        (red(0, 0), red(image.width() - 1, image.height() - 1))
    }

    #[test]
    fn only_simple_jpegs_are_kept_as_baseline() {
        let plain = encode(gradient(60, 40), ImageFormat::Jpeg);
        let gray = GrayImage::from_pixel(60, 40, ::image::Luma([90]));
        for data in [
            plain.clone(),
            encode(gray, ImageFormat::Jpeg),
            oriented(&plain, 1),
        ] {
            assert!(baseline(data.clone(), 500).unwrap() == data);
        }
        // An extended one differs only in its marker if it has 8 bits.
        let (_, at) = markers(&plain).find(|(m, _)| *m == 0xc0).unwrap();
        let mut extended = plain.clone();
        extended[at + 1] = 0xc1;
        let copy = baseline(extended.clone(), 500).unwrap();
        assert_eq!(size(&copy), (60, 40));
        // Embedded ones aren't replaced.
        assert!(embedded(extended.clone()).unwrap() == extended);

        assert!(simple(&plain) && !simple(&extended));
        let (mut cmyk, mut deep) = (plain.clone(), plain);
        cmyk[at + 9] = 4;
        deep[at + 4] = 12;
        assert!(!simple(&cmyk) && !simple(&deep));
    }

    #[test]
    fn encoded_images_are_upright() {
        let small = encode(halves(600, 300), ImageFormat::Jpeg);
        let large = encode(halves(1500, 900), ImageFormat::Jpeg);
        for (orientation, corners) in [
            (2, (false, true)),
            (3, (false, true)),
            (4, (true, false)),
            (5, (true, false)),
            (6, (true, false)),
            (7, (false, true)),
            (8, (false, true)),
        ] {
            let upright = |copy: &[u8], (long, short)| {
                let want = match orientation {
                    2..5 => (long, short),
                    _ => (short, long),
                };
                assert_eq!(size(copy), want, "{orientation}");
                assert_eq!(red_corners(copy), corners, "{orientation}");
            };
            let small = oriented(&small, orientation);
            assert!(embedded(small.clone()).unwrap() == small);
            assert!(scaled(small.clone(), 600).unwrap() == small);
            upright(&baseline(small.clone(), 600).unwrap(), (600, 300));
            upright(&baseline(small.clone(), 400).unwrap(), (400, 200));
            upright(&scaled(small.clone(), 400).unwrap(), (400, 200));
            let large = oriented(&large, orientation);
            upright(&embedded(large).unwrap(), (1024, 614));
            let shown = thumbnail(&small).unwrap();
            assert_eq!(shown.width > shown.height, orientation < 5);
            assert_eq!(red_corners(&shown.png), corners);
        }
    }

    #[test]
    fn thumbnails_are_small_pngs() {
        for (w, h, want) in [
            (20, 10, (20, 10)),
            (960, 480, (480, 240)),
            (1, 960, (1, 480)),
        ] {
            let small = encode(gradient(w, h), ImageFormat::Jpeg);
            let small = thumbnail(&small).unwrap();
            assert_eq!((small.width, small.height), want);
            let info = Info::of(&small.png).unwrap();
            assert_eq!(info.format, ImageFormat::Png);
            assert_eq!((info.width, info.height), want);
        }
        assert!(thumbnail(b"\x1b_Gno").is_none());
    }

    #[test]
    fn every_kind_of_png_becomes_rgb() {
        let color = |image: DynamicImage| {
            let copy = embedded(encode(image, ImageFormat::Png)).unwrap();
            let copy = ::image::load_from_memory(&copy).unwrap();
            copy.into_rgb8().get_pixel(4, 4).0
        };
        let near = |got: [u8; 3], want: [u8; 3]| {
            let close = got.iter().zip(want).all(|(a, b)| a.abs_diff(b) < 4);
            assert!(close, "{got:?} {want:?}");
        };
        let clear = RgbaImage::from_pixel(8, 8, Rgba([255, 255, 255, 0]));
        near(color(clear.into()), [0, 0, 0]);
        let half = RgbaImage::from_pixel(8, 8, Rgba([200, 100, 0, 128]));
        near(color(half.into()), [100, 50, 0]);
        let gray = GrayImage::from_pixel(8, 8, ::image::Luma([90]));
        near(color(gray.into()), [90, 90, 90]);
        let deep = RgbImage::from_pixel(8, 8, Rgb([10, 200, 90]));
        let deep = DynamicImage::from(deep).into_rgb16();
        near(color(deep.into()), [10, 200, 90]);
    }

    #[test]
    fn damage_is_found() {
        for format in [ImageFormat::Jpeg, ImageFormat::Png] {
            let mut data = encode(gradient(200, 200), format);
            data.truncate(data.len() / 2);
            assert!(Info::of(&data).is_ok(), "{format:?}");
            assert!(embedded(data).is_err(), "{format:?}");
        }
        for data in [&b""[..], b"cover", b"GIF89a\x01\0\x01\0\0\0\0"] {
            let err = embedded(data.to_vec()).unwrap_err();
            assert_eq!(err, "not a JPEG or PNG image");
        }
    }

    /// If this fails after updating a crate, every cover that isn't embedded
    /// as it is will be written again. Change `RULES` along with it.
    #[test]
    fn copies_have_not_changed() {
        let png = encode(gradient(1500, 1100), ImageFormat::Png);
        let jpeg = encode(gradient(1500, 1100), ImageFormat::Jpeg);
        for (name, original, want) in [
            ("PNG", png, "def5b08a35458edaad24cc5d79151b87"),
            ("JPEG", jpeg, "a2c6b0316f3d8eabc1c9ab58dfb8ce98"),
            (
                "progressive JPEG",
                PROGRESSIVE.to_vec(),
                "462785a0ceccab8dd1e42c57cb37f56c",
            ),
        ] {
            let copy = embedded(original).unwrap();
            assert_eq!(Data::hash(&copy).hex(), want, "{name}");
        }
    }

    /// Real ones take minutes in a debug build, so only the headers of these
    /// say that they are large.
    #[test]
    fn very_large_images_are_decoded_up_to_a_limit() {
        let error = |side: u32| {
            let pixel = RgbaImage::new(1, 1);
            let mut png = encode(pixel, ImageFormat::Png);
            let side = side.to_be_bytes();
            png[16..24].copy_from_slice(&[side, side].concat());
            let crc = crc32(&png[12..29]).to_be_bytes();
            png[29..33].copy_from_slice(&crc);
            embedded(png).unwrap_err()
        };
        let limit = "pixels are too many to decode";
        assert!(!error(12_000).contains(limit));
        assert_eq!(error(17_000), format!("17000x17000 {limit}"));
        assert_eq!(error(60_000), format!("60000x60000 {limit}"));
    }

    fn crc32(data: &[u8]) -> u32 {
        !data.iter().fold(!0, |crc, byte| {
            (0..8).fold(crc ^ u32::from(*byte), |crc, _| {
                (crc >> 1) ^ (0xedb8_8320 * (crc & 1))
            })
        })
    }
}
