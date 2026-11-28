//! Image decoding and preprocessing: decode -> EXIF orientation -> RGB -> square resize
//! -> scale to [0,1] -> normalize -> CHW float tensor.
//!
//! This mirrors the Hugging Face SigLIP preprocessing (direct resize to the model's
//! resolution without center crop, bilinear with antialiasing). The resize uses SIMD
//! (`fast_image_resize`): about 16x faster than `image::imageops::resize` on a 12 MP photo, with pixel
//! values within 1 of it. Differences against PIL's kernel remain small; verify retrieval quality.

use fast_image_resize::{images::Image, FilterType, PixelType, ResizeAlg, ResizeOptions, Resizer};
use image::{ImageDecoder, ImageReader, Limits};
use std::io::Cursor;

/// Largest accepted side, pixel count (64 MP) and decoder allocation per image.
const MAX_SIDE: u32 = 16_384;
const MAX_PIXELS: u64 = 64_000_000;
const MAX_ALLOC: u64 = 256 * 1024 * 1024;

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

    // Guard against decompression bombs (a tiny file declaring a huge canvas). Several images are decoded
    // in parallel, so the bounds are per image: at most MAX_PIXELS and MAX_ALLOC bytes.
    let mut limits = Limits::default();
    limits.max_image_width = Some(MAX_SIDE);
    limits.max_image_height = Some(MAX_SIDE);
    limits.max_alloc = Some(MAX_ALLOC);
    reader.limits(limits);

    let mut decoder = reader
        .into_decoder()
        .map_err(|e| DecodeError(format!("cannot decode image: {e}")))?;
    let (w, h) = decoder.dimensions();
    if u64::from(w) * u64::from(h) > MAX_PIXELS {
        return Err(DecodeError(format!("image too large ({w}x{h}); at most {MAX_PIXELS} pixels are supported")));
    }
    let orientation = decoder.orientation().ok();
    let mut img = image::DynamicImage::from_decoder(decoder)
        .map_err(|e| DecodeError(format!("cannot decode image: {e}")))?;
    if let Some(o) = orientation {
        img.apply_orientation(o);
    }

    let rgb = img.into_rgb8(); // moves instead of copying when the decoder already produced RGB8
    let (width, height) = rgb.dimensions();
    let src = Image::from_vec_u8(width, height, rgb.into_raw(), PixelType::U8x3)
        .map_err(|e| DecodeError(format!("unexpected image buffer: {e}")))?;
    let mut dst = Image::new(size, size, PixelType::U8x3);
    let opts = ResizeOptions::new().resize_alg(ResizeAlg::Convolution(FilterType::Bilinear));
    Resizer::new()
        .resize(&src, &mut dst, &opts)
        .map_err(|e| DecodeError(format!("resizing failed: {e}")))?;

    let plane = (size * size) as usize;
    let mut out = vec![0f32; 3 * plane];
    for (i, px) in dst.buffer().chunks_exact(3).enumerate() {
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
