using System;
using System.Collections.Generic;
using System.IO;
using KeePassLib;
using KeePassLib.Delegates;
using KeePassLib.Keys;
using KeePassLib.Serialization;

public static class KdbxUuidCheck
{
    private static int Main(string[] args)
    {
        if (args.Length != 3)
        {
            Console.Error.WriteLine("usage: KdbxUuidCheck MODE PATH PASSWORD");
            return 2;
        }

        string mode = args[0];
        bool roundTrip = mode.EndsWith("-roundtrip", StringComparison.Ordinal);
        if (roundTrip) mode = mode.Substring(0, mode.Length - "-roundtrip".Length);
        if (mode != "keepass2" && mode != "kp2a")
        {
            Console.Error.WriteLine("unknown reader mode: {0}", args[0]);
            return 2;
        }

        PwDatabase database = Open(args[1], args[2]);
        bool includeGroups = (mode == "keepass2");
        HashSet<PwUuid> seen = new HashSet<PwUuid>();
        int groups = 0;
        int entries = 0;
        bool duplicate = false;

        GroupHandler groupHandler = delegate(PwGroup group)
        {
            ++groups;
            if (includeGroups && !seen.Add(group.Uuid)) duplicate = true;
            return !duplicate;
        };
        EntryHandler entryHandler = delegate(PwEntry entry)
        {
            ++entries;
            if (!seen.Add(entry.Uuid)) duplicate = true;
            return !duplicate;
        };

        groupHandler(database.RootGroup);
        if (!duplicate)
            database.RootGroup.TraverseTree(TraversalMethod.PreOrder, groupHandler, entryHandler);

        if (duplicate)
        {
            Console.Error.WriteLine("duplicate live object UUID detected");
            return 1;
        }

        if (roundTrip) Save(database, args[1]);

        Console.WriteLine("valid groups={0} entries={1}", groups, entries);
        return 0;
    }

    private static void Save(PwDatabase database, string path)
    {
        string temporaryPath = path + ".roundtrip";
        using (FileStream stream = File.Create(temporaryPath))
        {
            new KdbxFile(database).Save(stream, null, KdbxFormat.Default, null);
        }
        File.Delete(path);
        File.Move(temporaryPath, path);
    }

#if KP2A
    private static PwDatabase Open(string path, string password)
    {
        CompositeKey key = PasswordKey(password);
        IOConnectionInfo connection = IOConnectionInfo.FromPath(path);
        PwDatabase database = new PwDatabase();
        database.New(connection, key, Path.GetFileNameWithoutExtension(path));
        using (FileStream stream = File.OpenRead(path))
        {
            new KdbxFile(database).Load(stream, KdbxFormat.Default, null);
        }
        return database;
    }
#else
    private static PwDatabase Open(string path, string password)
    {
        PwDatabase database = new PwDatabase();
        database.Open(IOConnectionInfo.FromPath(path), PasswordKey(password), null);
        return database;
    }
#endif

    private static CompositeKey PasswordKey(string password)
    {
        CompositeKey key = new CompositeKey();
        key.AddUserKey(new KcpPassword(password));
        return key;
    }
}
