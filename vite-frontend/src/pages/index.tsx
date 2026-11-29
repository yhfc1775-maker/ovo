import { useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";
import toast from "react-hot-toast";
import { Turnstile } from "@marsidev/react-turnstile";
import { motion } from "framer-motion";

import { Card, CardBody, CardHeader } from "@/shadcn-bridge/heroui/card";
import { Input } from "@/shadcn-bridge/heroui/input";
import { Button } from "@/shadcn-bridge/heroui/button";
import {
  WALLPAPER_LOAD_FAILED_EVENT,
  WALLPAPER_LOAD_SUCCEEDED_EVENT,
  isWallpaperLoadFailed,
  siteConfig,
} from "@/config/site";
import { VersionFooter } from "@/components/version-footer";
import { BrandLogo } from "@/components/brand-logo";
import {
  login,
  LoginData,
  checkCaptcha,
  getPublicConfigByName,
  getPasskeyStatus,
  beginPasskeyLogin,
  finishPasskeyLogin,
} from "@/api";
import { writeLoginSession } from "@/utils/session";
import { getPasskey, PasskeyDataError } from "@/utils/passkey";
import { extractApiErrorMessage } from "@/api/error-message";
import { useWebViewMode } from "@/hooks/useWebViewMode";

interface LoginForm {
  username: string;
  password: string;
  captchaId: string;
}

export default function IndexPage() {
  const [form, setForm] = useState<LoginForm>({
    username: "",
    password: "",
    captchaId: "",
  });
  const [loading, setLoading] = useState(false);
  const [errors, setErrors] = useState<Partial<LoginForm>>({});
  const [showCaptcha, setShowCaptcha] = useState(false);
  const [siteKey, setSiteKey] = useState("");
  const [passkeyEnabled, setPasskeyEnabled] = useState(false);
  // 站点标题跟随配置更新（无缓存首次打开时，异步配置回来后刷新标题）
  const [siteName, setSiteName] = useState(siteConfig.name);
  // W2-UX-01（访客侧）：壁纸探针失败时在卡片下提示已用默认背景。
  const [wallpaperFailed, setWallpaperFailed] = useState(() =>
    isWallpaperLoadFailed(),
  );

  useEffect(() => {
    const onConfigUpdate = () => setSiteName(siteConfig.name);

    window.addEventListener("site-config-updated", onConfigUpdate);

    return () =>
      window.removeEventListener("site-config-updated", onConfigUpdate);
  }, []);

  useEffect(() => {
    const onFailed = () => setWallpaperFailed(true);
    const onSucceeded = () => setWallpaperFailed(false);

    window.addEventListener(WALLPAPER_LOAD_FAILED_EVENT, onFailed);
    window.addEventListener(WALLPAPER_LOAD_SUCCEEDED_EVENT, onSucceeded);

    return () => {
      window.removeEventListener(WALLPAPER_LOAD_FAILED_EVENT, onFailed);
      window.removeEventListener(
        WALLPAPER_LOAD_SUCCEEDED_EVENT,
        onSucceeded,
      );
    };
  }, []);
  const navigate = useNavigate();
  const isWebView = useWebViewMode();

  useEffect(() => {
    if (
      window.isSecureContext &&
      typeof window.PublicKeyCredential !== "undefined"
    ) {
      getPasskeyStatus()
        .then((res) => setPasskeyEnabled(res.code === 0 && res.data.enabled))
        .catch(() => setPasskeyEnabled(false));
    }
  }, []);

  const handlePasskeyLogin = async () => {
    setLoading(true);
    try {
      const begin = await beginPasskeyLogin();

      if (begin.code !== 0) {
        toast.error(begin.msg || "无法使用通行证密钥登录");

        return;
      }
      const credential = await getPasskey(begin.data.options);
      const result = await finishPasskeyLogin(begin.data.sessionId, credential);

      if (result.code !== 0) {
        toast.error(result.msg || "通行证密钥登录失败");

        return;
      }
      writeLoginSession(result.data);
      toast.success("登录成功");
      navigate(
        result.data.requirePasswordChange ? "/change-password" : "/dashboard",
      );
    } catch (error) {
      // E1-06：解码失败是数据/兼容问题，不得与用户取消同文案掩盖。
      // AUD-20：不用 error.message（原始异常文本），用固定文案。
      if (error instanceof PasskeyDataError) {
        toast.error("通行证密钥数据无效，请重试或改用密码登录");
      } else {
        toast.error("通行证密钥登录已取消或失败");
      }
    } finally {
      setLoading(false);
    }
  };

  // 验证表单
  const validateForm = (): boolean => {
    const newErrors: Partial<LoginForm> = {};

    if (!form.username.trim()) {
      newErrors.username = "请输入用户名";
    }

    if (!form.password.trim()) {
      newErrors.password = "请输入密码";
    } else if (form.password.length < 6) {
      newErrors.password = "密码长度至少6位";
    }

    setErrors(newErrors);

    return Object.keys(newErrors).length === 0;
  };

  // 处理输入变化
  const handleInputChange = (field: keyof LoginForm, value: string) => {
    setForm((prev) => ({ ...prev, [field]: value }));
    // 清除该字段的错误
    if (errors[field]) {
      setErrors((prev) => ({ ...prev, [field]: undefined }));
    }
  };

  // 执行登录请求
  const performLogin = async (captchaToken?: string) => {
    try {
      const finalCaptchaId =
        typeof captchaToken === "string" && captchaToken.trim()
          ? captchaToken
          : form.captchaId;

      const loginData: LoginData = {
        username: form.username.trim(),
        password: form.password,
        captchaId: finalCaptchaId,
      };

      const response = await login(loginData);

      if (response.code !== 0) {
        toast.error(response.msg || "登录失败");
        if (showCaptcha) {
          setForm((prev) => ({ ...prev, captchaId: "" }));
        }

        return;
      }

      // 检查是否需要强制修改密码
      if (response.data.requirePasswordChange) {
        writeLoginSession(response.data);
        toast.success("检测到默认密码，即将跳转到修改密码页面");
        navigate("/change-password");

        return;
      }

      // 保存登录信息
      writeLoginSession(response.data);

      // 登录成功
      toast.success("登录成功");
      navigate("/dashboard");
    } catch {
      toast.error("网络错误，请稍后重试");
    } finally {
      setLoading(false);
    }
  };

  const handleLogin = async () => {
    if (!validateForm()) return;

    setLoading(true);

    try {
      // 先检查是否需要验证码
      const checkResponse = await checkCaptcha();

      if (checkResponse.code !== 0) {
        toast.error(
          checkResponse.msg
            ? `检查验证码状态失败，请重试：${checkResponse.msg}`
            : "检查验证码状态失败，请重试",
        );
        setLoading(false);

        return;
      }

      // 根据返回值决定是否显示验证码
      if (checkResponse.data === 0) {
        await performLogin();
      } else {
        const configResp = await getPublicConfigByName("cloudflare_site_key");

        if (configResp.code === 0 && configResp.data && configResp.data.value) {
          setSiteKey(configResp.data.value);
          setShowCaptcha(true);
        } else {
          toast.error("未配置Cloudflare Site Key，请联系管理员");
          setLoading(false);
        }
      }
    } catch (error) {
      toast.error(extractApiErrorMessage(error, "网络错误，请稍后重试"));
      setLoading(false);
    }
  };

  const handleKeyPress = (e: React.KeyboardEvent) => {
    if (e.key === "Enter" && !loading) {
      handleLogin();
    }
  };

  return (
    <div className="relative flex flex-col min-h-screen bg-mesh-gradient overflow-hidden">
      <section className="flex flex-col items-center justify-center flex-1 w-full p-4 relative z-10">
        <motion.div
          animate={{ opacity: 1, y: 0 }}
          className="w-full max-w-[420px] px-4 sm:px-0"
          initial={{ opacity: 0, y: 8 }}
          transition={{ duration: 0.2, ease: [0.2, 0.7, 0.3, 1] }}
        >
          <Card className="w-full rounded-2xl shadow-lg p-2 sm:p-4">
            <CardHeader className="pb-0 pt-6 px-6 flex-col items-center">
              <BrandLogo className="w-14 h-14 rounded-2xl mb-4" size={56} />
              <h1 className="text-2xl font-bold tracking-tight text-foreground">
                {siteName}
              </h1>
              <p className="text-sm text-foreground mt-2 font-medium">
                Sign in to manage your networks
              </p>
            </CardHeader>
            <CardBody className="px-6 py-6 mt-2">
              <div className="flex flex-col gap-5">
                <Input
                  classNames={{
                    inputWrapper: "h-12 rounded-lg",
                    input: "text-base font-medium",
                  }}
                  errorMessage={errors.username}
                  isDisabled={loading}
                  isInvalid={!!errors.username}
                  label="Username"
                  placeholder="admin@user"
                  value={form.username}
                  variant="bordered"
                  onChange={(e) =>
                    handleInputChange("username", e.target.value)
                  }
                  onKeyDown={handleKeyPress}
                />

                <Input
                  classNames={{
                    inputWrapper: "h-12 rounded-lg",
                    input: "text-base font-medium tracking-wider",
                  }}
                  isDisabled={loading}
                  isInvalid={!!errors.password}
                  label="Password"
                  placeholder="••••••••"
                  type="password"
                  value={form.password}
                  variant="bordered"
                  onChange={(e) =>
                    handleInputChange("password", e.target.value)
                  }
                  onKeyDown={handleKeyPress}
                />

                <Button
                  className="mt-4 h-12 rounded-lg font-semibold text-base"
                  color="primary"
                  disabled={loading}
                  isLoading={loading}
                  onPress={handleLogin}
                >
                  {loading
                    ? showCaptcha
                      ? "Verifying..."
                      : "Signing in..."
                    : "Sign In"}
                </Button>
                {passkeyEnabled && (
                  <Button
                    className="h-12 rounded-lg"
                    disabled={loading}
                    variant="bordered"
                    onPress={() => void handlePasskeyLogin()}
                  >
                    选择通行证密钥登录
                  </Button>
                )}
              </div>
            </CardBody>
          </Card>
          {/* W2-UX-01：壁纸加载失败时点名提示，避免访客只见纯色却不知情。 */}
          {wallpaperFailed && (
            <p className="mt-3 text-center text-xs font-semibold text-foreground">
              背景图片加载失败，已使用默认背景
            </p>
          )}
        </motion.div>

        {/* 版权信息 - 固定在底部，不占据布局空间 */}

        <VersionFooter
          containerClassName="fixed inset-x-0 bottom-4 text-center py-4"
          poweredClassName="text-xs font-semibold text-foreground mx-auto mt-1 w-fit glass-surface rounded-full px-3 py-0.5"
          updateBadgeClassName="ml-2 inline-flex items-center rounded-full bg-rose-600 px-2 py-0.5 text-[10px] font-semibold tracking-wide text-white"
          version={isWebView ? siteConfig.app_version : siteConfig.version}
          versionClassName="text-xs font-semibold text-foreground mt-1 mx-auto w-fit glass-surface rounded-full px-3 py-1"
        />

        {/* 验证码弹层 */}
        {showCaptcha && siteKey && (
          <div className="fixed inset-0 z-50 flex items-center justify-center">
            {/* 背景遮罩层 - 模糊效果，暗黑模式下更深 */}
            <button
              className="absolute inset-0 bg-black/60 backdrop-blur-sm captcha-backdrop-enter"
              type="button"
              onClick={() => {
                setShowCaptcha(false);
                setLoading(false);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter" || e.key === " ") {
                  setShowCaptcha(false);
                  setLoading(false);
                }
              }}
            />
            {/* 验证码容器 */}
            <div className="glass-surface mb-4 relative z-50 p-6 rounded-lg shadow-xl">
              <div className="mb-4 text-center text-sm font-medium text-foreground">
                请完成安全验证
              </div>
              <div className="flex justify-center">
                <Turnstile
                  options={{
                    // LIGHT-ONLY: the app has no dark mode (removed
                    // 2026-11-02), so the captcha widget is pinned to
                    // its light theme instead of probing class/OS.
                    theme: "light",
                  }}
                  siteKey={siteKey}
                  onError={() => {
                    toast.error("验证失败，请刷新重试");
                    setLoading(false);
                  }}
                  onExpire={() => {
                    setForm((prev) => ({ ...prev, captchaId: "" }));
                  }}
                  onSuccess={(token) => {
                    setForm((prev) => ({ ...prev, captchaId: token }));
                    void performLogin(token);
                  }}
                />
              </div>
            </div>
          </div>
        )}
      </section>
    </div>
  );
}
