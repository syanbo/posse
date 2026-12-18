//go:build darwin

package deviceocr

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"runtime"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

type cgRect struct{ X, Y, W, H float64 }

type nsRange struct{ Location, Length uint64 }

type visionAPI struct {
	clsString, clsArray, clsDict, clsHandler, clsReq objc.Class

	poolPush func() unsafe.Pointer
	poolPop  func(unsafe.Pointer)

	colorSpaceRGB  func() uintptr
	colorSpaceRel  func(uintptr)
	dataProvCreate func(uintptr, unsafe.Pointer, uintptr, uintptr) uintptr
	dataProvRel    func(uintptr)
	cgImageCreate  func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uint32, uintptr, uintptr, bool, int32) uintptr
	cgImageRel     func(uintptr)
}

var loadVision = sync.OnceValues(func() (*visionAPI, error) {
	for _, path := range []string{
		"/System/Library/Frameworks/Foundation.framework/Foundation",
		"/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics",
		"/System/Library/Frameworks/Vision.framework/Vision",
	} {
		if _, err := purego.Dlopen(path, purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			return nil, ErrUnavailable
		}
	}
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, ErrUnavailable
	}
	var a visionAPI
	a.clsString = objc.GetClass("NSString")
	a.clsArray = objc.GetClass("NSArray")
	a.clsDict = objc.GetClass("NSDictionary")
	a.clsHandler = objc.GetClass("VNImageRequestHandler")
	a.clsReq = objc.GetClass("VNRecognizeTextRequest")
	if a.clsHandler == 0 || a.clsReq == 0 || a.clsString == 0 {
		return nil, ErrUnavailable
	}
	purego.RegisterLibFunc(&a.poolPush, purego.RTLD_DEFAULT, "objc_autoreleasePoolPush")
	purego.RegisterLibFunc(&a.poolPop, purego.RTLD_DEFAULT, "objc_autoreleasePoolPop")
	purego.RegisterLibFunc(&a.colorSpaceRGB, cg, "CGColorSpaceCreateDeviceRGB")
	purego.RegisterLibFunc(&a.colorSpaceRel, cg, "CGColorSpaceRelease")
	purego.RegisterLibFunc(&a.dataProvCreate, cg, "CGDataProviderCreateWithData")
	purego.RegisterLibFunc(&a.dataProvRel, cg, "CGDataProviderRelease")
	purego.RegisterLibFunc(&a.cgImageCreate, cg, "CGImageCreate")
	purego.RegisterLibFunc(&a.cgImageRel, cg, "CGImageRelease")
	return &a, nil
})

func Available() bool {
	_, err := loadVision()
	return err == nil
}

func RecognizeFile(ctx context.Context, path string, opts Options) ([]Box, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode image for OCR: %w", err)
	}
	return RecognizeImage(ctx, toRGBA(img), opts)
}

func RecognizeImage(ctx context.Context, img *image.RGBA, opts Options) ([]Box, error) {
	return recognizeInternal(ctx, img, "", opts)
}

// FindTextBoxes 在图像中定位所有包含 query 子串的精确像素矩形（优先通过 Vision boundingBoxForRange:error: 精确定位长文本中的局部链接）。
func FindTextBoxes(ctx context.Context, img *image.RGBA, query string, opts Options) ([]Box, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("query text is required")
	}
	return recognizeInternal(ctx, img, q, opts)
}

func recognizeInternal(ctx context.Context, img *image.RGBA, query string, opts Options) ([]Box, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if img == nil || img.Bounds().Empty() {
		return nil, errors.New("empty image for OCR")
	}
	api, err := loadVision()
	if err != nil {
		return nil, err
	}
	langs := opts.Languages
	if len(langs) == 0 {
		langs = []string{"zh-Hans", "en-US"}
	}

	if img.Bounds().Min != (image.Point{}) {
		img = toRGBA(img)
	}
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	stride := img.Stride
	// 复制一份像素缓冲区，避免 ctx 取消提前返回后调用方并发修改 img.Pix 引发竞态。
	pixCopy := make([]byte, len(img.Pix))
	copy(pixCopy, img.Pix)

	var out []Box
	var recErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		pool := api.poolPush()
		defer api.poolPop(pool)

		cs := api.colorSpaceRGB()
		if cs == 0 {
			recErr = errors.New("failed to create RGB color space")
			return
		}
		defer api.colorSpaceRel(cs)

		// kCGImageAlphaPremultipliedLast (1) | kCGBitmapByteOrder32Big (4 << 12) 对应 Go image.RGBA 内存布局。
		const bitmapInfo = uint32(1 | (4 << 12))
		defer runtime.KeepAlive(pixCopy)
		prov := api.dataProvCreate(0, unsafe.Pointer(&pixCopy[0]), uintptr(len(pixCopy)), 0)
		if prov == 0 {
			recErr = errors.New("failed to create image data provider")
			return
		}
		defer api.dataProvRel(prov)

		cgImg := api.cgImageCreate(
			uintptr(w), uintptr(h), 8, 32, uintptr(stride),
			cs, bitmapInfo, prov, 0, false, 0,
		)
		if cgImg == 0 {
			recErr = errors.New("failed to create CGImage for OCR")
			return
		}
		defer api.cgImageRel(cgImg)

		emptyDict := objc.Send[objc.ID](objc.ID(api.clsDict), objc.RegisterName("dictionary"))
		handlerAlloc := objc.Send[objc.ID](objc.ID(api.clsHandler), objc.RegisterName("alloc"))
		handler := objc.Send[objc.ID](handlerAlloc, objc.RegisterName("initWithCGImage:options:"), cgImg, emptyDict)
		if handler == 0 {
			recErr = errors.New("failed to initialize Vision request handler")
			return
		}
		defer objc.Send[uintptr](handler, objc.RegisterName("release"))

		reqAlloc := objc.Send[objc.ID](objc.ID(api.clsReq), objc.RegisterName("alloc"))
		req := objc.Send[objc.ID](reqAlloc, objc.RegisterName("init"))
		if req == 0 {
			recErr = errors.New("failed to initialize Vision text request")
			return
		}
		defer objc.Send[uintptr](req, objc.RegisterName("release"))

		// 显式使用 VNRecognizeTextRequestRevision2：避免部分 macOS Apple Silicon 上
		// Revision 3 首次调用后污染进程 E5RT 状态导致后续识别报 CRImageReaderError error 1，
		// 同时完整保留中英文高精度识别与 boundingBoxForRange:error: 子串定位。
		objc.Send[uintptr](req, objc.RegisterName("setRevision:"), uint64(2))

		// VNRequestTextRecognitionLevelAccurate=0, Fast=1
		level := int64(1)
		if opts.Accurate {
			level = 0
		}
		objc.Send[uintptr](req, objc.RegisterName("setRecognitionLevel:"), level)
		objc.Send[uintptr](req, objc.RegisterName("setUsesLanguageCorrection:"), true)

		nsLangs := make([]objc.ID, 0, len(langs))
		for _, lang := range langs {
			if id := nsString(api.clsString, lang); id != 0 {
				nsLangs = append(nsLangs, id)
			}
		}
		if len(nsLangs) > 0 {
			langArr := objc.Send[objc.ID](objc.ID(api.clsArray), objc.RegisterName("arrayWithObjects:count:"), unsafe.Pointer(&nsLangs[0]), uint64(len(nsLangs)))
			objc.Send[uintptr](req, objc.RegisterName("setRecognitionLanguages:"), langArr)
		}

		reqArr := objc.Send[objc.ID](objc.ID(api.clsArray), objc.RegisterName("arrayWithObject:"), req)
		var nsErr objc.ID
		ok := objc.Send[bool](handler, objc.RegisterName("performRequests:error:"), reqArr, unsafe.Pointer(&nsErr))
		if !ok {
			msg := goString(nsErrorDesc(nsErr))
			if msg == "" {
				msg = "Vision OCR request failed"
			}
			recErr = errors.New(msg)
			return
		}

		results := objc.Send[objc.ID](req, objc.RegisterName("results"))
		if results == 0 {
			return
		}
		count := objc.Send[int](results, objc.RegisterName("count"))
		selAt := objc.RegisterName("objectAtIndex:")
		selTop := objc.RegisterName("topCandidates:")
		selFirst := objc.RegisterName("firstObject")
		selStr := objc.RegisterName("string")
		selConf := objc.RegisterName("confidence")
		selBox := objc.RegisterName("boundingBox")
		selBoxForRange := objc.RegisterName("boundingBoxForRange:error:")

		out = make([]Box, 0, count)
		for i := range count {
			obs := objc.Send[objc.ID](results, selAt, i)
			if obs == 0 {
				continue
			}
			cands := objc.Send[objc.ID](obs, selTop, uint64(1))
			if cands == 0 {
				continue
			}
			top := objc.Send[objc.ID](cands, selFirst)
			if top == 0 {
				continue
			}
			txt := goString(objc.Send[objc.ID](top, selStr))
			if txt == "" {
				continue
			}
			conf := objc.Send[float32](top, selConf)
			box := objc.Send[cgRect](obs, selBox)
			lineRect := visionBoxToRect(box.X, box.Y, box.W, box.H, w, h)
			if lineRect.Empty() {
				continue
			}
			if query == "" {
				out = append(out, Box{Text: txt, Confidence: conf, Bounds: lineRect})
				continue
			}
			ranges := utf16SubstringRanges(txt, query)
			if len(ranges) == 0 {
				continue
			}
			totalUTF16 := uint64(len(utf16.Encode([]rune(txt))))
			for _, rg := range ranges {
				subRect := image.Rectangle{}
				var rangeErr objc.ID
				subObs := objc.Send[objc.ID](top, selBoxForRange, nsRange{Location: rg[0], Length: rg[1]}, unsafe.Pointer(&rangeErr))
				if subObs != 0 {
					sb := objc.Send[cgRect](subObs, selBox)
					subRect = visionBoxToRect(sb.X, sb.Y, sb.W, sb.H, w, h)
				}
				if subRect.Empty() {
					subRect = proportionalSubRect(lineRect, rg[0], rg[1], totalUTF16)
				}
				out = append(out, Box{Text: query, Confidence: conf, Bounds: subRect})
			}
		}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return out, recErr
	}
}

func toRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok && rgba.Bounds().Min == (image.Point{}) {
		return rgba
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

func nsString(cls objc.Class, s string) objc.ID {
	b := append([]byte(s), 0)
	return objc.Send[objc.ID](objc.ID(cls), objc.RegisterName("stringWithUTF8String:"), unsafe.Pointer(&b[0]))
}

func goString(id objc.ID) string {
	if id == 0 {
		return ""
	}
	p := objc.Send[unsafe.Pointer](id, objc.RegisterName("UTF8String"))
	if p == nil {
		return ""
	}
	var n int
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

func nsErrorDesc(err objc.ID) objc.ID {
	if err == 0 {
		return 0
	}
	return objc.Send[objc.ID](err, objc.RegisterName("localizedDescription"))
}
