"""
@title: SA Audit
@nickname: 内容审核
@description: 星鉴 sa-audit 内容审核服务原样封装：文本 / 图片 / 视频进，审核结论出（未成年、二维码、广告水印、血腥暴力、联系方式、外链）。
"""

NODE_CLASS_MAPPINGS = {}
NODE_DISPLAY_NAME_MAPPINGS = {}

try:
    from .nodes import NODE_CLASS_MAPPINGS as _CLS, NODE_DISPLAY_NAME_MAPPINGS as _NAMES

    NODE_CLASS_MAPPINGS.update(_CLS)
    NODE_DISPLAY_NAME_MAPPINGS.update(_NAMES)
    print("### SAAudit: Loaded")
except ImportError as exc:
    print(f"### SAAudit: Import failed with error: {exc}")


__all__ = ["NODE_CLASS_MAPPINGS", "NODE_DISPLAY_NAME_MAPPINGS"]
