//! Image decoding and preprocessing: decode -> EXIF orientation -> RGB -> square resize
//! -> scale to [0,1] -> normalize -> CHW float tensor.
//!
//! This mirrors the Hugging Face SigLIP preprocessing (direct resize to the model's
//! resolution without center crop). Differences in the resampling kernel against PIL
//! cause small numeric deviations; verify retrieval quality on real examples.

use image::{imageops::FilterType, ImageDecoder, ImageReader, Limits};
use std::io::Cursor;

#[derive(Debug)]
pub struct DecodeError(pub String);

impl std::fmt::Display for DecodeError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.0)
    }
}
impl std::error::Error for DecodeError {}

/// Returns `3 * size * size` floats in CHW order.
pub fn preprocess(
    bytes: &[u8],
    size: u32,
    mean: [f32; 3],
    std: [f32; 3],
) -> Result<Vec<f32>, DecodeError> {
    let mut reader = ImageReader::new(Cursor::new(bytes))
        .with_guessed_format()
        .map_err(|e| DecodeError(format!("cannot detect image format: {e}")))?;

    // Guard against decompression bombs (a tiny file declaring a huge canvas).
    let mut limits = Limits::default();
    limits.max_image_width = Some(16_384);
    limits.max_image_height = Some(16_384);
    limits.max_alloc = Some(512 * 1024 * 1024);
    reader.limits(limits);

    let mut decoder = reader
        .into_decoder()
        .map_err(|e| DecodeError(format!("cannot decode image: {e}")))?;
    let orientation = decoder.orientation().ok();
    let mut img = image::DynamicImage::from_decoder(decoder)
        .map_err(|e| DecodeError(format!("cannot decode image: {e}")))?;
    if let Some(o) = orientation {
        img.apply_orientation(o);
    }

    let rgb = img.to_rgb8();
    let resized = image::imageops::resize(&rgb, size, size, FilterType::Triangle);

    let plane = (size * size) as usize;
    let mut out = vec![0f32; 3 * plane];
    for (i, px) in resized.pixels().enumerate() {
        for c in 0..3 {
            out[c * plane + i] = (px[c] as f32 / 255.0 - mean[c]) / std[c];
        }
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;
    use image::{ImageFormat, Rgb, RgbImage};

    fn png(w: u32, h: u32, color: [u8; 3]) -> Vec<u8> {
        let img = RgbImage::from_pixel(w, h, Rgb(color));
        let mut buf = Cursor::new(Vec::new());
        img.write_to(&mut buf, ImageFormat::Png).unwrap();
        buf.into_inner()
    }

    #[test]
    fn output_shape_and_normalization() {
        // White -> (1 - 0.5) / 0.5 = 1.0; black -> -1.0.
        let white = preprocess(&png(40, 20, [255; 3]), 16, [0.5; 3], [0.5; 3]).unwrap();
        assert_eq!(white.len(), 3 * 16 * 16);
        assert!(white.iter().all(|v| (v - 1.0).abs() < 1e-5));
        let black = preprocess(&png(8, 8, [0; 3]), 16, [0.5; 3], [0.5; 3]).unwrap();
        assert!(black.iter().all(|v| (v + 1.0).abs() < 1e-5));
    }

    #[test]
    fn channels_are_planar_chw() {
        // Pure red: channel 0 = 1.0, channels 1 and 2 = -1.0.
        let v = preprocess(&png(10, 10, [255, 0, 0]), 4, [0.5; 3], [0.5; 3]).unwrap();
        let plane = 16;
        assert!(v[..plane].iter().all(|x| (x - 1.0).abs() < 1e-5));
        assert!(v[plane..].iter().all(|x| (x + 1.0).abs() < 1e-5));
    }

    #[test]
    fn per_channel_mean_std_are_applied() {
        let v = preprocess(&png(4, 4, [255; 3]), 2, [0.0, 0.5, 1.0], [1.0, 0.5, 2.0]).unwrap();
        assert!((v[0] - 1.0).abs() < 1e-5); // (1-0)/1
        assert!((v[4] - 1.0).abs() < 1e-5); // (1-0.5)/0.5
        assert!(v[8].abs() < 1e-5); // (1-1)/2
    }

    #[test]
    fn garbage_is_rejected() {
        assert!(preprocess(b"definitely not an image", 16, [0.5; 3], [0.5; 3]).is_err());
        assert!(preprocess(&[], 16, [0.5; 3], [0.5; 3]).is_err());
    }
}
