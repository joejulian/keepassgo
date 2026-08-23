using System;

namespace Android.Graphics
{
    public sealed class Bitmap { }
}

namespace Android.Webkit
{
    public sealed class Placeholder { }
}

namespace Java.Text
{
    public sealed class Placeholder { }

    public static class Log
    {
        public static void Warn(string tag, string message) { }
    }
}

namespace Java.IO
{
    public class FileNotFoundException : System.IO.FileNotFoundException { }
}

namespace keepass2android
{
    public static class Kp2aLog
    {
        public static void Log(string message) { }
        public static void LogUnexpectedError(Exception exception) { }
    }
}

namespace KeePassLib.Utility
{
    public static class GfxUtil
    {
        public static Android.Graphics.Bitmap LoadImage(byte[] data)
        {
            return null;
        }
    }
}

namespace KeePassLib.Cryptography.KeyDerivation
{
    public enum Argon2Type
    {
        D = 0,
        ID = 2
    }

    public sealed class Argon2Kdf : KdfEngine
    {
        private readonly Argon2Type type;

        public Argon2Kdf(Argon2Type type)
        {
            this.type = type;
        }

        public override KeePassLib.PwUuid Uuid
        {
            get
            {
                byte[] value = (type == Argon2Type.ID)
                    ? new byte[] { 0x9E, 0x29, 0x8B, 0x19, 0x56, 0xDB, 0x47, 0x73, 0xB2, 0x3D, 0xFC, 0x3E, 0xC6, 0xF0, 0xA1, 0xE6 }
                    : new byte[] { 0xEF, 0x63, 0x6D, 0xDF, 0x8C, 0x29, 0x44, 0x4B, 0x91, 0xF7, 0xA9, 0xA4, 0x03, 0xE3, 0x0A, 0x0C };
                return new KeePassLib.PwUuid(value);
            }
        }

        public override string Name
        {
            get { return (type == Argon2Type.ID) ? "Argon2id" : "Argon2d"; }
        }

        public override byte[] GetSeed(KdfParameters parameters)
        {
            return parameters.GetByteArray("S");
        }

        public override byte[] Transform(byte[] message, KdfParameters parameters)
        {
            throw new NotSupportedException("The headless interoperability test uses AES-KDF fixtures.");
        }
    }
}
